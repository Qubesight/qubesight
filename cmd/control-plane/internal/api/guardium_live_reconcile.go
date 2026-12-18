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
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/chmut"
	"github.com/qubesight/control-plane/internal/coldtier"

	"github.com/qubesight/control-plane/internal/auth"
)

// Live (SNMP/LEEF) <-> archive (restore) deduplication.
//
// The same Guardium event arrives first through the live path (less detailed: the LEEF template carries no verb/object/session id/result), then from the archive (very detailed). The identity of the two rows
// differs (live: random; archive: from the archive key), so ReplacingMergeTree does not merge them and every event would be counted twice.
//
// Decision: THE ARCHIVE WINS. The archive row is treated as a superset of the live row; the matching live row is deleted (before deleting, fields that are EMPTY in the archive are
// filled in from the live row: guardium_live_reconcile_merge.go), leaving a single detailed record ("missing fields get filled"). A live row that does not match
// (did not enter the archive / not restored yet) stays; an archive row that does not match is left as inserted. Each round leaves a trace that keeps the essence of the deleted live row (including raw LEEF) for 180 days
// (guardium_live_reconcile_pairs) and writes a summary row (guardium_live_reconcile_log). Deletion is a ClickHouse mutation. Live rows that have been finalized in the cold tier
// (written to the locked store as "fin") are not deleted (coldFinalizedBefore).

const (
	liveRowSource  = "kafka:raw-db-logs" // source value of live Guardium LEEF rows (the worker's default Kafka source)
	liveRowProduct = "Guardium"

	reconcileChunk       = 6 * time.Hour    // range in which live rows are loaded into memory
	reconcileWindow      = 10 * time.Minute // window in which archive rows are loaded and matched
	reconcileDeleteBatch = 500
	reconcileRunTimeout  = 15 * time.Minute

	// live rows may carry local time from before the fix (up to +14 h ahead): the selection range is widened by this much
	reconcileLiveSkew = 14*time.Hour + 30*time.Minute
)

const liveReconcileLogDDL = `CREATE TABLE IF NOT EXISTS guardium_live_reconcile_log (
	run_id UUID,
	started_at DateTime64(3),
	finished_at DateTime64(3),
	trigger LowCardinality(String),
	device LowCardinality(String),
	source_file String,
	window_from DateTime64(3),
	window_to DateTime64(3),
	live_candidates UInt32,
	archive_candidates UInt32,
	matched UInt32,
	matched_tier2 UInt32,
	deleted UInt32,
	kept_violation UInt32,
	unmatched_live UInt32,
	unmatched_archive UInt32,
	dry_run UInt8,
	error String,
	duration_ms UInt32
) ENGINE = MergeTree ORDER BY (started_at, run_id)`

const liveReconcilePairsDDL = `CREATE TABLE IF NOT EXISTS guardium_live_reconcile_pairs (
	run_id UUID,
	at DateTime64(3),
	live_log_id UUID,
	live_sql_timestamp DateTime64(3),
	live_received_at DateTime64(3),
	live_true_ts DateTime64(3),
	archive_log_id UUID,
	archive_sql_timestamp DateTime64(3),
	tier UInt8,
	deleted UInt8,
	client_ip String,
	client_port String,
	server_ip String,
	server_port String,
	db_user String,
	sql_query String,
	live_raw_payload String
) ENGINE = MergeTree ORDER BY (at, run_id) TTL toDateTime(at) + INTERVAL 180 DAY`

// ReconcileOptions is the scope of one reconcile round.
type ReconcileOptions struct {
	Trigger    string    // restore | manual
	Device     string    // only the archive rows of this device (source = "restore:<device>"); empty: all
	SourceFile string    // only the rows of this archive file; if empty From/To are required
	From, To   time.Time // real UTC range of the archive rows (if SourceFile is given and this is empty, the file's own range)
	DryRun     bool      // true: nothing is written/deleted, only the counts are returned
}

// ReconcileResult is the summary of a round.
type ReconcileResult struct {
	RunID             string    `json:"run_id"`
	Trigger           string    `json:"trigger"`
	Device            string    `json:"device,omitempty"`
	SourceFile        string    `json:"source_file,omitempty"`
	From              time.Time `json:"from"`
	To                time.Time `json:"to"`
	DryRun            bool      `json:"dry_run"`
	LiveCandidates    int       `json:"live_candidates"`
	ArchiveCandidates int       `json:"archive_candidates"`
	Matched           int       `json:"matched"`
	MatchedTier2      int       `json:"matched_tier2"` // a single mutual candidate on the same connection + second although the SQL text differs
	Deleted           int       `json:"deleted"`       // deleted live rows (dry-run: to be deleted)
	KeptViolation     int       `json:"kept_violation"`
	KeptFinalized     int       `json:"kept_finalized"` // matched but finalized in the cold tier (locked): not deleted
	UnmatchedLive     int       `json:"unmatched_live"`
	UnmatchedArchive  int       `json:"unmatched_archive"`
	DurationMs        int64     `json:"duration_ms"`
	Error             string    `json:"error,omitempty"`
	// Senders: the result for senders with a proven mapping (trap-sending units that match this device's archive); Unmatched > 0 is the "live record with no counterpart in the archive" alarm.
	Senders []SenderGap `json:"senders,omitempty"`
}

func (gm *GuardiumManager) ensureLiveReconcileTables(ctx context.Context) error {
	for _, ddl := range []string{liveReconcileLogDDL, liveReconcilePairsDDL, liveReconcileSendersDDL, dashRepairQueueDDL} {
		if err := gm.Repo.Conn.Exec(ctx, ddl); err != nil {
			return fmt.Errorf("birleştirme tabloları: %w", err)
		}
	}
	return nil
}

func archivePredicate(opts ReconcileOptions) (string, []interface{}) {
	where := "request_type IN ('DB_SQL', 'EXCEPTION') AND source LIKE 'restore:%'"
	var args []interface{}
	if opts.Device != "" {
		where += " AND source = ?"
		args = append(args, "restore:"+opts.Device)
	}
	if opts.SourceFile != "" {
		where += " AND source_file = ?"
		args = append(args, opts.SourceFile)
	}
	return where, args
}

// reconcileLive merges live rows with archive rows (see the file header). On error the windows done up to that point stand (each window is consistent in itself)
// and the round can be rerun: a matched live row has been deleted, so it does not match again.
func (gm *GuardiumManager) reconcileLive(ctx context.Context, opts ReconcileOptions) (res ReconcileResult, err error) {
	started := time.Now()
	res = ReconcileResult{RunID: uuid.NewString(), Trigger: opts.Trigger, Device: opts.Device, SourceFile: opts.SourceFile, DryRun: opts.DryRun}
	if res.Trigger == "" {
		res.Trigger = "manual"
	}
	if gm.Repo == nil || gm.Repo.Conn == nil {
		return res, errors.New("ClickHouse bağlantısı yok")
	}
	if err := gm.ensureLiveReconcileTables(ctx); err != nil {
		return res, err
	}
	defer func() {
		res.DurationMs = time.Since(started).Milliseconds()
		if err != nil {
			res.Error = err.Error()
		}
		gm.writeReconcileLog(res, started)
		if res.Deleted > 0 && !res.DryRun {
			auth.Emit(context.Background(), auth.Event{Category: "data", Action: "live_reconcile", Outcome: "success", Severity: "notice", Actor: "system",
				TargetType: "global_db_activity_logs", TargetID: res.RunID, Details: map[string]any{"trigger": res.Trigger, "device": res.Device, "source_file": res.SourceFile,
					"matched": res.Matched, "deleted": res.Deleted, "unmatched_live": res.UnmatchedLive, "unmatched_archive": res.UnmatchedArchive}})
		}
	}()

	archWhere, archArgs := archivePredicate(opts)
	from, to := opts.From.UTC(), opts.To.UTC()
	if from.IsZero() || to.IsZero() {
		var mn, mx time.Time
		var n uint64
		q := "SELECT min(sql_timestamp), max(sql_timestamp), count() FROM global_db_activity_logs WHERE " + archWhere
		if err := gm.Repo.Conn.QueryRow(ctx, q, archArgs...).Scan(&mn, &mx, &n); err != nil {
			return res, fmt.Errorf("arşiv aralığı: %w", err)
		}
		if n == 0 {
			return res, nil
		}
		if from.IsZero() {
			from = mn.UTC()
		}
		if to.IsZero() {
			to = mx.UTC().Add(time.Second)
		}
	}
	res.From, res.To = from, to
	if !to.After(from) {
		return res, nil
	}

	usedLive, countedLive, liveSender := map[string]bool{}, map[string]bool{}, map[string]string{}
	finalBefore := gm.coldFinalizedBefore(ctx)
	for cs := from.Truncate(reconcileWindow); cs.Before(to); cs = cs.Add(reconcileChunk) {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		ce := cs.Add(reconcileChunk)
		// live rows are searched only in the range the archive covers (those outside the range are neither matched nor counted)
		// The EXCEPTION of a failed statement is inside the range while the statement itself may be slightly earlier: the load range starts reconcileExceptionLag earlier. The candidate COUNT includes only
		// rows that fall in the range (and are not duplicated across chunks).
		live, lerr := gm.loadLiveRows(ctx, maxTime(cs, from).Add(-reconcileExceptionLag), minTime(ce, to).Add(2*time.Second))
		if lerr != nil {
			return res, lerr
		}
		for _, l := range live {
			if !l.TS.Before(from) && l.TS.Before(to) && !countedLive[l.ID] {
				countedLive[l.ID] = true
				liveSender[l.ID] = l.Sender
				res.LiveCandidates++
			}
		}
		if len(live) == 0 {
			// still count the archive candidates (so the summary is correct)
			var n uint64
			if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs WHERE "+archWhere+" AND sql_timestamp >= ? AND sql_timestamp < ?", append(append([]interface{}{}, archArgs...), maxTime(cs, from), minTime(ce, to))...).Scan(&n); err == nil {
				res.ArchiveCandidates += int(n)
				res.UnmatchedArchive += int(n)
			}
			continue
		}
		sort.SliceStable(live, func(i, j int) bool { return live[i].TS.Before(live[j].TS) })
		for w := cs; w.Before(ce) && w.Before(to); w = w.Add(reconcileWindow) {
			we := w.Add(reconcileWindow)
			if we.Before(from) {
				continue
			}
			// First check whether there is a live candidate in this window (in memory, cheap); if not, archive rows are not loaded, only counted. Because the EXCEPTION row of a failed statement is
			// written after the statement, live rows up to reconcileExceptionLag before the start of the window are also candidates; a live row matches only once per round (usedLive).
			lo := sort.Search(len(live), func(i int) bool { return !live[i].TS.Before(w.Add(-reconcileExceptionLag)) })
			var cand []liveRow
			for i := lo; i < len(live) && !live[i].TS.After(we.Add(reconcileTolerance)); i++ {
				if !usedLive[live[i].ID] {
					cand = append(cand, live[i])
				}
			}
			if len(cand) == 0 {
				var n uint64
				cq := "SELECT count() FROM global_db_activity_logs WHERE " + archWhere + " AND sql_timestamp >= ? AND sql_timestamp < ?"
				if err := gm.Repo.Conn.QueryRow(ctx, cq, append(append([]interface{}{}, archArgs...), maxTime(w, from), minTime(we, to))...).Scan(&n); err != nil {
					return res, fmt.Errorf("arşiv sayımı: %w", err)
				}
				res.ArchiveCandidates += int(n)
				res.UnmatchedArchive += int(n)
				continue
			}
			arch, aerr := gm.loadArchiveRows(ctx, archWhere, archArgs, w.Add(-reconcileExceptionLag), we.Add(reconcileExceptionLag))
			if aerr != nil {
				return res, aerr
			}
			// archive rows this window OWNS: neighboring rows on the boundary are loaded only as candidates
			owned := 0
			for _, a := range arch {
				if !a.TS.Before(w) && a.TS.Before(we) && !a.TS.Before(from) && a.TS.Before(to) {
					owned++
				}
			}
			res.ArchiveCandidates += owned
			if len(arch) == 0 {
				continue
			}
			lev := make([]reconcileEvent, len(cand))
			for i, c := range cand {
				lev[i] = c.reconcileEvent
			}
			aev := make([]reconcileEvent, len(arch))
			for i, a := range arch {
				aev[i] = a
			}
			pairs := matchLiveToArchive(lev, aev, reconcileTolerance)
			var apply []appliedPair
			matchedArch := map[int]bool{}
			for _, p := range pairs {
				a := arch[p.Arch]
				if a.TS.Before(w) || !a.TS.Before(we) {
					continue // row of the neighboring window: handled in that window's round
				}
				c := cand[p.Live]
				usedLive[c.ID] = true
				matchedArch[p.Arch] = true
				res.Matched++
				if p.Tier == 2 {
					res.MatchedTier2++
				}
				if !finalBefore.IsZero() && c.Received.Before(finalBefore) {
					// This live row was finalized and written to the locked store (the "fin" block): if deleted, ClickHouse would diverge from the locked copy. It is kept.
					res.KeptFinalized++
					continue
				}
				if hasViolation(c.reconcileEvent) {
					// Violation info (rule/severity/violation id) can exist only in the live row; deleting it could lose the info. The row is kept.
					res.KeptViolation++
					continue
				}
				apply = append(apply, appliedPair{live: c, arch: a, tier: p.Tier})
			}
			res.UnmatchedArchive += owned - len(matchedArch)
			if len(apply) == 0 {
				continue
			}
			res.Deleted += len(apply)
			if opts.DryRun {
				continue
			}
			if err := gm.applyPairs(ctx, res.RunID, apply); err != nil {
				res.Deleted -= len(apply)
				return res, err
			}
		}
	}
	res.UnmatchedLive = 0
	for id := range countedLive {
		if !usedLive[id] {
			res.UnmatchedLive++
		}
	}
	if res.UnmatchedLive < 0 {
		res.UnmatchedLive = 0
	}
	if err := gm.writeSenderGaps(ctx, &res, senderGaps(liveSender, countedLive, usedLive)); err != nil {
		return res, fmt.Errorf("gönderen sonuçları yazılamadı (birleştirme tamamlandı): %w", err)
	}
	return res, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// liveRow holds the matching fields of the live row and the extra fields needed for the trace.
type liveRow struct {
	reconcileEvent
	Received   time.Time
	RawPayload string
	Sender     string // sender_ip: the Guardium unit that sent the trap
}

type appliedPair struct {
	live liveRow
	arch reconcileEvent
	tier int
}

// loadLiveRows loads the live Guardium rows whose TRUE time falls in the range [from, to). Prepared statements (JDBC etc.) arrive in a live trap as RAW_STATEMENT (text with $1) and
// BIND_DATA (text with values); in the archive both are DB_SQL rows with exactly the same text in the same second (lab 2026-10-19: 25/25), so they are counted as candidates too.
// Since the sql_timestamp of pre-fix rows may carry local time, the selection range is widened forward; the true time is found with liveTrueTime and those outside the range are dropped.
func (gm *GuardiumManager) loadLiveRows(ctx context.Context, from, to time.Time) ([]liveRow, error) {
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT toString(log_id), sql_timestamp, received_at, client_ip, client_port, server_ip, server_port, db_user, sql_query, violation_id, raw_payload,
		session_id, construct_id, succeeded, sender_ip
		FROM global_db_activity_logs
		WHERE source = ? AND product = ? AND request_type IN ('DB_SQL', 'SQL_LANG', 'RAW_STATEMENT', 'BIND_DATA') AND sql_timestamp >= ? AND sql_timestamp < ?
		ORDER BY received_at DESC LIMIT 1 BY log_id`, liveRowSource, liveRowProduct, from.Add(-30*time.Minute), to.Add(reconcileLiveSkew))
	if err != nil {
		return nil, fmt.Errorf("canlı satırlar: %w", err)
	}
	defer rows.Close()
	var out []liveRow
	for rows.Next() {
		var r liveRow
		var stored, received time.Time
		if err := rows.Scan(&r.ID, &stored, &received, &r.ClientIP, &r.ClientPort, &r.ServerIP, &r.ServerPort, &r.User, &r.SQL, &r.Violation, &r.RawPayload, &r.SessionID, &r.ConstructID, &r.Succeeded, &r.Sender); err != nil {
			return nil, err
		}
		r.StoredTS, r.Received = stored.UTC(), received.UTC()
		r.TS = liveTrueTime(r.StoredTS, r.Received)
		if r.TS.Before(from) || !r.TS.Before(to) {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (gm *GuardiumManager) loadArchiveRows(ctx context.Context, where string, args []interface{}, from, to time.Time) ([]reconcileEvent, error) {
	q := `SELECT toString(log_id), sql_timestamp, client_ip, client_port, server_ip, server_port, db_user, sql_query, violation_id, session_id, construct_id, request_type
		FROM global_db_activity_logs WHERE ` + where + ` AND sql_timestamp >= ? AND sql_timestamp < ?
		ORDER BY received_at DESC LIMIT 1 BY log_id`
	rows, err := gm.Repo.Conn.Query(ctx, q, append(append([]interface{}{}, args...), from, to)...)
	if err != nil {
		return nil, fmt.Errorf("arşiv satırları: %w", err)
	}
	defer rows.Close()
	var out []reconcileEvent
	for rows.Next() {
		var e reconcileEvent
		var ts time.Time
		if err := rows.Scan(&e.ID, &ts, &e.ClientIP, &e.ClientPort, &e.ServerIP, &e.ServerPort, &e.User, &e.SQL, &e.Violation, &e.SessionID, &e.ConstructID, &e.Kind); err != nil {
			return nil, err
		}
		e.TS, e.StoredTS = ts.UTC(), ts.UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// applyPairs deletes the matched live rows and writes the trace. The trace is written first (so the essence of the row to be deleted is not lost), then the delete mutation runs; if the delete fails the trace row
// stays at deleted=0 and the round can be rerun.
func (gm *GuardiumManager) applyPairs(ctx context.Context, runID string, pairs []appliedPair) error {
	now := time.Now().UTC()
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `INSERT INTO guardium_live_reconcile_pairs (run_id, at, live_log_id, live_sql_timestamp, live_received_at, live_true_ts, archive_log_id, archive_sql_timestamp, tier, deleted,
		client_ip, client_port, server_ip, server_port, db_user, sql_query, live_raw_payload)`)
	if err != nil {
		return err
	}
	for _, p := range pairs {
		if err := batch.Append(uuid.MustParse(runID), now, uuid.MustParse(p.live.ID), p.live.StoredTS, p.live.Received, p.live.TS, uuid.MustParse(p.arch.ID), p.arch.StoredTS, uint8(p.tier), uint8(0),
			p.live.ClientIP, p.live.ClientPort, p.live.ServerIP, p.live.ServerPort, p.live.User, truncateRunes(p.live.SQL, 4000), ""); err != nil {
			_ = batch.Abort()
			return err
		}
	}
	if err := batch.Send(); err != nil {
		return err
	}
	for i := 0; i < len(pairs); i += reconcileDeleteBatch {
		end := i + reconcileDeleteBatch
		if end > len(pairs) {
			end = len(pairs)
		}
		ids := make([]string, 0, end-i)
		minTS, maxTS := pairs[i].live.StoredTS, pairs[i].live.StoredTS
		for _, p := range pairs[i:end] {
			ids = append(ids, p.live.ID)
			minTS, maxTS = minTime(minTS, p.live.StoredTS), maxTime(maxTS, p.live.StoredTS)
		}
		// The upper bound may have milliseconds; the positional parameter truncates to seconds (chSecondCeil): so that the latest row is not left undeleted.
		maxTS = chSecondCeil(maxTS)
		// Fields empty in the archive but filled in the live row are carried to the archive row BEFORE deleting (guardium_live_reconcile_merge.go); if they cannot be carried the live row is not deleted.
		if n, err := gm.mergeLiveIntoArchive(ctx, pairs[i:end]); err != nil {
			return fmt.Errorf("canlı satırın alanları arşiv satırına taşınamadı (canlı satırlar silinmedi): %w", err)
		} else if n > 0 {
			log.Printf("[live-reconcile] the empty fields of %d archive rows were filled from the live row (run %s)", n, runID)
		}
		// The days of the rows to be deleted are written to the summary repair queue BEFORE deleting (dash_repair.go): the summaries have counted these rows and cannot undo the count; if it cannot be written nothing is deleted.
		if err := gm.markDashRepair(ctx, "live_reconcile", "source = 'kafka:raw-db-logs' AND product = 'Guardium' AND sql_timestamp >= ? AND sql_timestamp <= ? AND log_id IN (?)", minTS, maxTS, ids); err != nil {
			return fmt.Errorf("özet onarım işareti yazılamadı (canlı satırlar silinmedi): %w", err)
		}
		bumpTableGen() // before the mutation (coldtier_tableread.go)
		// NoStack: a scheduled run must not pile a second DELETE on a table whose earlier one is unfinished (chmut).
		if err := gm.Repo.Conn.Exec(chmut.NoStack(ctx, "guardium live reconcile"), "ALTER TABLE global_db_activity_logs DELETE WHERE source = 'kafka:raw-db-logs' AND product = 'Guardium' AND sql_timestamp >= ? AND sql_timestamp <= ? AND log_id IN (?) SETTINGS mutations_sync = 1",
			minTS, maxTS, ids); err != nil {
			return fmt.Errorf("canlı satırlar silinemedi: %w", err)
		}
		InvalidateReportExecCache()
		// The trace row should say that the delete happened (deleted=1). If it cannot be written the delete is not undone; the trace still carries the match, only the flag stays 0.
		if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE guardium_live_reconcile_pairs UPDATE deleted = 1 WHERE run_id = ? AND live_log_id IN (?) SETTINGS mutations_sync = 1", uuid.MustParse(runID), ids); err != nil {
			log.Printf("[live-reconcile] could not write the trace flag (deleted=1) (run %s): %v", runID, err)
		}
	}
	return nil
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (gm *GuardiumManager) writeReconcileLog(res ReconcileResult, started time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dry := uint8(0)
	if res.DryRun {
		dry = 1
	}
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_live_reconcile_log (run_id, started_at, finished_at, trigger, device, source_file, window_from, window_to, live_candidates, archive_candidates,
		matched, matched_tier2, deleted, kept_violation, unmatched_live, unmatched_archive, dry_run, error, duration_ms) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uuid.MustParse(res.RunID), started.UTC(), time.Now().UTC(), res.Trigger, res.Device, res.SourceFile, res.From, res.To, uint32(res.LiveCandidates), uint32(res.ArchiveCandidates),
		uint32(res.Matched), uint32(res.MatchedTier2), uint32(res.Deleted), uint32(res.KeptViolation), uint32(res.UnmatchedLive), uint32(res.UnmatchedArchive), dry, res.Error, uint32(res.DurationMs)); err != nil {
		log.Printf("[live-reconcile] could not write the summary record: %v", err)
	}
}

// reconcileAfterRestore merges the live copies in the range of an archive file after that file has been written to ClickHouse. An error does not fail the restore: the merge
// can be rerun later by hand (or at the next restore).
func (gm *GuardiumManager) reconcileAfterRestore(ctx context.Context, device, fileName string) {
	ctx, cancel := context.WithTimeout(ctx, reconcileRunTimeout)
	defer cancel()
	res, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "restore", Device: device, SourceFile: fileName})
	switch {
	case err != nil:
		log.Printf("[live-reconcile] %s: the merge could not finish (the restore was not affected; it can be re-run manually): %v", fileName, err)
	case res.LiveCandidates > 0 || res.Deleted > 0:
		log.Printf("[live-reconcile] %s: %d live records merged with the archive (deleted=%d, kept because of violation info=%d, unmatched live=%d, unmatched archive=%d, matched with different SQL=%d)",
			fileName, res.Matched-res.KeptViolation, res.Deleted, res.KeptViolation, res.UnmatchedLive, res.UnmatchedArchive, res.MatchedTier2)
	}
}

// LiveReconcileHandler: /api/v1/admin/guardium/live-reconcile
//
//	GET  -> recent rounds (guardium_live_reconcile_log) and days not yet reflected in the dashboards (summary_repair_pending_days)
//	POST {from, to, device?, source_file?, dry_run?} -> a reconcile round; dry_run defaults to TRUE (counts only: nothing is deleted); for a real round dry_run:false must be given explicitly.
func (gm *GuardiumManager) LiveReconcileHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if err := gm.ensureLiveReconcileTables(ctx); err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		rows, err := gm.Repo.Conn.Query(ctx, `SELECT toString(run_id), started_at, trigger, device, source_file, window_from, window_to, live_candidates, archive_candidates, matched, matched_tier2,
			deleted, kept_violation, unmatched_live, unmatched_archive, dry_run, error, duration_ms FROM guardium_live_reconcile_log ORDER BY started_at DESC LIMIT 50`)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id, trig, dev, file, errMsg string
			var st, wf, wt time.Time
			var live, arch, matched, t2, deleted, kept, ul, ua, dur uint32
			var dry uint8
			if err := rows.Scan(&id, &st, &trig, &dev, &file, &wf, &wt, &live, &arch, &matched, &t2, &deleted, &kept, &ul, &ua, &dry, &errMsg, &dur); err != nil {
				writeJSONErrorFrom(w, http.StatusInternalServerError, err)
				return
			}
			out = append(out, map[string]any{"run_id": id, "started_at": st.UTC(), "trigger": trig, "device": dev, "source_file": file, "from": wf.UTC(), "to": wt.UTC(), "live_candidates": live,
				"archive_candidates": arch, "matched": matched, "matched_tier2": t2, "deleted": deleted, "kept_violation": kept, "unmatched_live": ul, "unmatched_archive": ua, "dry_run": dry == 1, "error": errMsg, "duration_ms": dur})
		}
		rows.Close()
		// Which days are waiting if the reflection of deleted live rows into the dashboards (summary repair) is in progress (dash_repair.go); empty: the dashboards are consistent with the raw table.
		pending := []string{}
		if items, perr := gm.dashRepairPending(ctx); perr == nil {
			for _, it := range items {
				pending = append(pending, it.Day)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"runs": out, "summary_repair_pending_days": pending})
	case http.MethodPost:
		var in struct {
			From       string `json:"from"`
			To         string `json:"to"`
			Device     string `json:"device"`
			SourceFile string `json:"source_file"`
			DryRun     *bool  `json:"dry_run"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
			return
		}
		opts := ReconcileOptions{Trigger: "manual", Device: strings.TrimSpace(in.Device), SourceFile: strings.TrimSpace(in.SourceFile), DryRun: in.DryRun == nil || *in.DryRun}
		if opts.DryRun {
			auth.SuppressRequestAudit(r) // the default dry run only counts what a reconcile would delete: not a change
		}
		parse := func(s string) (time.Time, bool) {
			s = strings.TrimSpace(s)
			if s == "" {
				return time.Time{}, true
			}
			for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
				if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
					return t, true
				}
			}
			return time.Time{}, false
		}
		var ok1, ok2 bool
		if opts.From, ok1 = parse(in.From); !ok1 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("from geçerli bir zaman değil", "from is not a valid time"))
			return
		}
		if opts.To, ok2 = parse(in.To); !ok2 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("to geçerli bir zaman değil", "to is not a valid time"))
			return
		}
		if opts.SourceFile == "" && (opts.From.IsZero() || opts.To.IsZero()) {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("from ve to (UTC) ya da source_file gerekli", "from and to (UTC) or source_file are required"))
			return
		}
		if opts.To.Sub(opts.From) > 31*24*time.Hour {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("aralık en çok 31 gün olabilir", "the range can be at most 31 days"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), reconcileRunTimeout)
		defer cancel()
		res, err := gm.reconcileLive(ctx, opts)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_ = json.NewEncoder(w).Encode(res)
	default:
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET/POST gerekli", "GET/POST required"))
	}
}

// coldFinalizedBefore is the boundary of live rows finalized in the cold tier (written to the locked store as "fin"): live rows that arrived
// before this moment are no longer deleted. Returns zero if the cold tier is off.
func (gm *GuardiumManager) coldFinalizedBefore(ctx context.Context) time.Time {
	db := gm.getDB()
	if db == nil {
		return time.Time{}
	}
	var t sql.NullTime
	if err := db.QueryRowContext(ctx, `SELECT max(block_start) FROM cold_blocks WHERE kind = 'fin'`).Scan(&t); err != nil || !t.Valid {
		return time.Time{}
	}
	return t.Time.UTC().Add(coldtier.BlockDur)
}

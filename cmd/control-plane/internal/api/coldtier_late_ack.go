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
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Persistent record of late rows and administrator approval (2.0.138).
//
// "Extra" rows belonging to a day outside the window or already sealed are an OPEN violation; they are not locked by themselves. When the administrator sees the violation's row count (N), day and block and
// says "Complete the archive with N rows" the request is written to cold_late_acks (persistent), the background round locks the rows into late-row files and for each file leaves
// a persistent record in cold_late_completions ("N rows locked at time T by X"; also as an object in the locked store). The violation closes only by this path:
// if there are more rows than the approved N (if the data changed after the approval) the job fails and the rows are not locked.

// ColdLateRecord is a persistent late-row record.
type ColdLateRecord struct {
	ID         int64     `json:"id"`
	BlockStart time.Time `json:"block_start"`
	Kind       string    `json:"kind"` // blk | fin
	Days       []string  `json:"days"`
	Mode       string    `json:"mode"` // auto | acknowledged | earlier_build
	AckID      int64     `json:"ack_id,omitempty"`
	Rows       int64     `json:"rows"`
	LockedAt   time.Time `json:"locked_at"`
	LockedBy   string    `json:"locked_by"`
	Note       string    `json:"note,omitempty"`
	Sealed     bool      `json:"sealed"` // the persistent record object was written to the locked store
}

// ColdLateAck is an administrator approval request.
type ColdLateAck struct {
	ID           int64      `json:"id"`
	Scope        string     `json:"scope"` // block | day
	BlockStart   time.Time  `json:"block_start,omitzero"`
	Kind         string     `json:"kind,omitempty"`
	Day          string     `json:"day,omitempty"`
	ExpectedRows int64      `json:"expected_rows"`
	RequestedBy  string     `json:"requested_by"`
	RequestedAt  time.Time  `json:"requested_at"`
	Note         string     `json:"note"`
	Status       string     `json:"status"` // requested | running | done | failed | expired
	Rows         int64      `json:"rows"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	Error        string     `json:"error,omitempty"`
	ErrorEN      string     `json:"error_en,omitempty"`
	// Digest: the digest (count:sum:xor) of the unlocked row set the approval pins: the runner recomputes it before writing.
	Digest string `json:"digest,omitempty"`
}

// ColdLateIssue is an error or wait seen on a day or block during completion/sealing.
type ColdLateIssue struct {
	Scope     string    `json:"scope"`      // day | block
	ID        string    `json:"id"`         // YYYYMMDD or the block start
	Message   string    `json:"message"`    // Turkish (or the text in its source)
	MessageEN string    `json:"message_en"` // English
	Hold      bool      `json:"hold"`       // true: not an error, a wait reason
	TriedAt   time.Time `json:"tried_at,omitzero"`
}

// ColdLateInfo is the late-row section of the status.
type ColdLateInfo struct {
	WindowMinutes int64            `json:"window_minutes"`
	Hold          *ColdHold        `json:"hold,omitempty"`
	Issues        []ColdLateIssue  `json:"issues"`
	AwaitingAck   int64            `json:"awaiting_ack"` // an open violation awaiting administrator approval (completable)
	PendingAcks   int64            `json:"pending_acks"` // an approved but not yet locked request
	RecordsTotal  int64            `json:"records_total"`
	RowsTotal     int64            `json:"rows_total"`
	Recent        []ColdLateRecord `json:"recent"`
	// Exceptions: "Seal without N rows" decisions (persistent record; at most coldExceptionListMax; the remaining count EXACTLY in ExceptionsMore). The decision's rows are in the locked quarantine
	// (NOT in the archive record). ExceptionRows: the rows of VALID (sealed, not superseded) decisions; PendingExceptions/Rows: decisions whose quarantine is not yet locked (invalid);
	// SupersededRows: decisions whose rows were later taken into the archive (not in ExceptionRows: no double counting). ExceptionsInvalid: legacy/rejected decisions.
	Exceptions           []ColdLateException `json:"exceptions"`
	ExceptionsTotal      int64               `json:"exceptions_total"`
	ExceptionsMore       int64               `json:"exceptions_more"`
	ExceptionRows        int64               `json:"exception_rows"`
	PendingExceptions    int64               `json:"pending_exceptions"`
	PendingExceptionRows int64               `json:"pending_exception_rows"`
	SupersededExceptions int64               `json:"superseded_exceptions"`
	SupersededRows       int64               `json:"superseded_rows"`
	ExceptionsInvalid    int64               `json:"exceptions_invalid"`
	QuarantinedFileCount int64               `json:"quarantined_files"`
	WithdrawnExceptions  int64               `json:"withdrawn_exceptions"`
	// CatalogConflicts: the decision in the locked store and the decision with the same id in PostgreSQL differ and could not be resolved (fourth review M2); an administrator review is needed.
	CatalogConflicts []ColdCatalogConflict `json:"catalog_conflicts"`
}

// coldExceptionListMax: the most decisions listed in the status and verification output (the remainder is given EXACTLY with the "N more" counter).
const coldExceptionListMax = 200

// MarshalJSON: empty collections are written as [] not null (so that the UI and the evidence pack do not meet null).
func (l ColdLateInfo) MarshalJSON() ([]byte, error) {
	type alias ColdLateInfo
	a := alias(l)
	if a.Issues == nil {
		a.Issues = []ColdLateIssue{}
	}
	if a.Recent == nil {
		a.Recent = []ColdLateRecord{}
	}
	if a.Exceptions == nil {
		a.Exceptions = []ColdLateException{}
	}
	if a.CatalogConflicts == nil {
		a.CatalogConflicts = []ColdCatalogConflict{}
	}
	return json.Marshal(a)
}

func (s *ColdTierService) lateRecords(ctx context.Context, where string, args []any, limit int) ([]ColdLateRecord, error) {
	q := `SELECT id, block_start, kind, days, mode, coalesce(ack_id, 0), rows, locked_at, locked_by, note, object_key <> '' FROM cold_late_completions`
	if where != "" {
		q += " WHERE " + where
	}
	q += fmt.Sprintf(" ORDER BY locked_at DESC, id DESC LIMIT %d", limit)
	rows, err := s.db().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ColdLateRecord{}
	for rows.Next() {
		var r ColdLateRecord
		var days pq.StringArray
		if err := rows.Scan(&r.ID, &r.BlockStart, &r.Kind, &days, &r.Mode, &r.AckID, &r.Rows, &r.LockedAt, &r.LockedBy, &r.Note, &r.Sealed); err != nil {
			return nil, err
		}
		r.Days, r.BlockStart, r.LockedAt = []string(days), r.BlockStart.UTC(), r.LockedAt.UTC()
		if r.Days == nil {
			r.Days = []string{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// lateInfo fills the late-row section of the status.
func (s *ColdTierService) lateInfo(ctx context.Context) ColdLateInfo {
	li := ColdLateInfo{WindowMinutes: int64(coldLateWindow / time.Minute), Issues: []ColdLateIssue{}, Recent: []ColdLateRecord{}, Exceptions: []ColdLateException{}, CatalogConflicts: []ColdCatalogConflict{}}
	db := s.db()
	if db == nil {
		return li
	}
	li.Hold = s.loadFloorHold(ctx)
	_ = db.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(rows), 0) FROM cold_late_completions`).Scan(&li.RecordsTotal, &li.RowsTotal)
	if rec, err := s.lateRecords(ctx, "", nil, 20); err == nil {
		li.Recent = rec
	}
	tot := s.exceptionTotals(ctx)
	li.ExceptionsTotal, li.ExceptionRows, li.PendingExceptions, li.PendingExceptionRows = tot.Total, tot.ActiveRows, tot.PendingCount, tot.PendingRows
	li.SupersededExceptions, li.SupersededRows, li.ExceptionsInvalid, li.QuarantinedFileCount = tot.SupersededCount, tot.SupersededRows, tot.InvalidCount, tot.QuarantinedFiles
	li.WithdrawnExceptions = tot.WithdrawnCount
	li.CatalogConflicts = s.catalogConflicts(ctx)
	if xs, more, err := s.exceptionList(ctx, "", nil, coldExceptionListMax, false); err == nil {
		if xs == nil {
			xs = []ColdLateException{} // an empty list is [] not null (assertNoNil: status fields carry no nil slice)
		}
		li.Exceptions, li.ExceptionsMore = xs, more
	}
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM cold_late_acks WHERE status IN ('requested', 'running')`).Scan(&li.PendingAcks)
	_ = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM cold_blocks WHERE `+coldBlockViolationOpen+` AND violation IS NOT NULL
			AND coalesce((violation->>'missing')::bigint, 0) = 0 AND coalesce((violation->>'modified')::bigint, 0) = 0 AND coalesce((violation->>'extra')::bigint, 0) > 0)
		+ (SELECT count(*) FROM cold_day_checks WHERE status = 'violation' AND violation IS NOT NULL
			AND coalesce((violation->>'missing')::bigint, 0) = 0 AND coalesce((violation->>'modified')::bigint, 0) = 0 AND coalesce((violation->>'extra')::bigint, 0) > 0)`).Scan(&li.AwaitingAck)
	rows, err := db.QueryContext(ctx, `(SELECT 'day', trim(day), heal_error, heal_error_en, coalesce(heal_tried_at, 'epoch'::timestamptz) FROM cold_day_checks WHERE heal_error <> '' ORDER BY day LIMIT 20)
		UNION ALL (SELECT 'block', block_start::text, heal_error, heal_error_en, coalesce(heal_tried_at, 'epoch'::timestamptz) FROM cold_blocks WHERE heal_error <> '' AND purged_at IS NULL AND (cardinality(days) = 0 OR NOT (merged_days @> days)) ORDER BY block_start LIMIT 20)`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var is ColdLateIssue
			if rows.Scan(&is.Scope, &is.ID, &is.Message, &is.MessageEN, &is.TriedAt) == nil {
				if strings.HasPrefix(is.Message, "hold: ") {
					is.Hold, is.Message = true, strings.TrimPrefix(is.Message, "hold: ")
					is.MessageEN = strings.TrimPrefix(is.MessageEN, "hold: ")
				}
				if is.MessageEN == "" {
					is.MessageEN = orStr(textEN(is.Message), is.Message)
				}
				is.TriedAt = is.TriedAt.UTC()
				li.Issues = append(li.Issues, is)
			}
		}
	}
	// Pending decisions that cannot be put into quarantine are also listed as visible errors (alarm "cold_lag|heal|decision|#N"): the administrator can withdraw them.
	if drows, err := db.QueryContext(ctx, `SELECT id, last_error, last_error_en, coalesce(tried_at, 'epoch'::timestamptz) FROM cold_late_exceptions WHERE state = 'pending' AND last_error <> '' ORDER BY id LIMIT 20`); err == nil {
		defer drows.Close()
		for drows.Next() {
			var id int64
			var is ColdLateIssue
			if drows.Scan(&id, &is.Message, &is.MessageEN, &is.TriedAt) == nil {
				is.Scope, is.ID, is.TriedAt = "decision", "#"+strconv.FormatInt(id, 10), is.TriedAt.UTC()
				if is.MessageEN == "" {
					is.MessageEN = is.Message
				}
				li.Issues = append(li.Issues, is)
			}
		}
	}
	return li
}

// ---- persistent record object (in the locked store) ----

type lateRecordObject struct {
	Version    int             `json:"version"`
	ID         int64           `json:"id"`
	BlockStart time.Time       `json:"block_start"`
	Kind       string          `json:"kind"`
	Days       []string        `json:"days"`
	Mode       string          `json:"mode"`
	AckID      int64           `json:"ack_id,omitempty"`
	Rows       int64           `json:"rows"`
	LockedAt   time.Time       `json:"locked_at"`
	LockedBy   string          `json:"locked_by"`
	LateBlocks json.RawMessage `json:"late_blocks"`
	Ack        *ColdLateAck    `json:"ack,omitempty"`
	Product    string          `json:"product_version"`
	Note       string          `json:"note,omitempty"`
}

const lateRecordPrefix = "late-records/v1/"

func lateRecordKey(id int64) string { return lateRecordPrefix + strconv.FormatInt(id, 10) + ".json" }

// freshRecordKey chooses the key of a persistent record object: key if the object does not exist; key and exists=true if it exists and is the SAME record (crashed between the write and the PostgreSQL update);
// <name>-N.json if it is another record's object (id collision after DR). A new version is never written over an existing locked object.
func (e *coldExporter) freshRecordKey(ctx context.Context, key string, same func(raw []byte) bool) (string, bool, error) {
	base := strings.TrimSuffix(key, ".json")
	for n := 0; n < 50; n++ {
		k := key
		if n > 0 {
			k = fmt.Sprintf("%s-%d.json", base, n)
		}
		var raw json.RawMessage
		found, err := e.st.GetJSON(ctx, k, &raw)
		if err != nil {
			return "", false, err
		}
		if !found {
			return k, false, nil
		}
		if same(raw) {
			return k, true, nil
		}
	}
	return "", false, errL("kayıt nesnesi için boş bir anahtar bulunamadı", "no free key for the record object")
}

// putRecordObject writes the record object and extends its lock to ColdYears years.
func (e *coldExporter) putRecordObject(ctx context.Context, key string, o any) error {
	if err := e.st.PutJSON(ctx, key, o); err != nil {
		return err
	}
	return e.extendRecordLock(ctx, key)
}

func (e *coldExporter) extendRecordLock(ctx context.Context, key string) error {
	_, err := e.st.ExtendRetention(ctx, key, e.cfg.DailyRetainUntil(time.Now()))
	return err
}

// sealLateRecords writes as locked objects the persistent records not yet written to the locked store (cold_late_completions.object_key empty; including records of the earlier build) and the accepted exceptions
// and extends their lock to ColdYears years. It does not write over any existing object (another key if ids collide). An error does not stop the round; the record stays in PostgreSQL
// and is retried in the next round.
func (e *coldExporter) sealLateRecords(ctx context.Context) {
	db := e.s.db()
	rows, err := db.QueryContext(ctx, `SELECT id, block_start, kind, days, mode, coalesce(ack_id, 0), rows, locked_at, locked_by, late_blocks, note FROM cold_late_completions
		WHERE object_key = '' ORDER BY id LIMIT 50`)
	if err != nil {
		log.Printf("[coldtier] could not read the persistent late row records: %v", err)
		return
	}
	var objs []lateRecordObject
	for rows.Next() {
		var o lateRecordObject
		var days pq.StringArray
		var lb []byte
		if err := rows.Scan(&o.ID, &o.BlockStart, &o.Kind, &days, &o.Mode, &o.AckID, &o.Rows, &o.LockedAt, &o.LockedBy, &lb, &o.Note); err != nil {
			rows.Close()
			return
		}
		o.Version, o.Days, o.LateBlocks, o.Product = 1, []string(days), json.RawMessage(lb), runningVersion()
		o.BlockStart, o.LockedAt = o.BlockStart.UTC(), o.LockedAt.UTC()
		objs = append(objs, o)
	}
	rows.Close()
	for _, o := range objs {
		if o.AckID > 0 {
			if a, err := e.s.loadAck(ctx, o.AckID); err == nil {
				o.Ack = a
			}
		}
		key, exists, err := e.freshRecordKey(ctx, lateRecordKey(o.ID), func(raw []byte) bool {
			var prev lateRecordObject
			return json.Unmarshal(raw, &prev) == nil && prev.ID == o.ID && prev.BlockStart.Equal(o.BlockStart) && prev.Kind == o.Kind && prev.Rows == o.Rows && prev.LockedAt.Equal(o.LockedAt)
		})
		if err != nil {
			log.Printf("[coldtier] could not choose a key for the persistent record object (%d): %v", o.ID, err)
			return
		}
		if !exists {
			if err := e.st.PutJSON(ctx, key, o); err != nil {
				log.Printf("[coldtier] could not write the persistent record object (%s): %v", key, err)
				return
			}
		}
		if err := e.extendRecordLock(ctx, key); err != nil {
			log.Printf("[coldtier] could not extend the lock of the persistent record object (%s): %v", key, err)
			return
		}
		_, _ = db.ExecContext(ctx, `UPDATE cold_late_completions SET object_key = $2 WHERE id = $1`, o.ID, key)
	}
}

func (s *ColdTierService) loadAck(ctx context.Context, id int64) (*ColdLateAck, error) {
	var a ColdLateAck
	var bs sql.NullTime
	var fin sql.NullTime
	err := s.db().QueryRowContext(ctx, `SELECT id, scope, block_start, kind, trim(day), expected_rows, requested_by, requested_at, note, status, rows, finished_at, error, error_en, digest FROM cold_late_acks WHERE id = $1`, id).
		Scan(&a.ID, &a.Scope, &bs, &a.Kind, &a.Day, &a.ExpectedRows, &a.RequestedBy, &a.RequestedAt, &a.Note, &a.Status, &a.Rows, &fin, &a.Error, &a.ErrorEN, &a.Digest)
	if err != nil {
		return nil, err
	}
	if bs.Valid {
		a.BlockStart = bs.Time.UTC()
	}
	if fin.Valid {
		t := fin.Time.UTC()
		a.FinishedAt = &t
	}
	a.RequestedAt = a.RequestedAt.UTC()
	return &a, nil
}

// ---- execution of an approved completion ----

// ackBlock is the unlocked rows of a block in an approval scope (block / event day): the count and the (log_id, received_at) digest.
type ackBlock struct {
	Kind   string
	Block  time.Time
	Day    string
	Rows   uint64
	Digest tupleDigest
}

// origCols are the recorded columns of an original block (the table's current columns if there is no record or it is empty).
func (e *coldExporter) origCols(ctx context.Context, sc lateScope) []coldCol {
	var raw []byte
	if err := e.s.db().QueryRowContext(ctx, `SELECT columns FROM cold_blocks WHERE block_start = $1 AND kind = $2`, sc.Block, sc.Kind).Scan(&raw); err == nil {
		var cols []coldCol
		if json.Unmarshal(raw, &cols) == nil && len(cols) > 0 {
			return cols
		}
	}
	return e.cols
}

// blockUnlockedStats is the digest of a block's (and optionally its day's) hot rows that are not in the locked copy. It is the SAME scope healBlock and verification use.
func (e *coldExporter) blockUnlockedStats(ctx context.Context, sc lateScope) (setStats, error) {
	cond, args, hotN, hotDays, err := e.s.blockScopeCond(ctx, e.st, sc)
	if err != nil || hotN == 0 {
		return setStats{}, err
	}
	us, _, err := e.s.unlockedForBlock(ctx, e.st, sc, e.origCols(ctx, sc), cond, args, hotDays)
	return us, err
}

// ackScope is the per-block breakdown of the unlocked rows in an approval scope and the total digest. Blocks with no transfer record (rows stamped BEFORE the first transferred block) are included too.
func (e *coldExporter) ackScope(ctx context.Context, a *ColdLateAck) ([]ackBlock, tupleDigest, error) {
	s := e.s
	var total tupleDigest
	if a.Scope == "block" {
		st, err := e.blockUnlockedStats(ctx, lateScope{Kind: a.Kind, Block: a.BlockStart})
		if err != nil {
			return nil, total, err
		}
		if st.N == 0 {
			return nil, total, nil
		}
		return []ackBlock{{Kind: a.Kind, Block: a.BlockStart, Rows: st.N, Digest: st.tupleDigest}}, st.tupleDigest, nil
	}
	if !dayRE.MatchString(a.Day) {
		return nil, total, errLf("geçersiz olay günü %q", "invalid event day %q", a.Day)
	}
	files, err := s.coldDayFiles(ctx, a.Day, a.Day, nil)
	if err != nil {
		return nil, total, err
	}
	src := coldUnionSource(e.st, files, e.cols)
	cond, args, err := s.dayScopeCond(ctx, a.Day)
	if err != nil {
		return nil, total, err
	}
	if cond, err = s.condWithQuarantine(ctx, e.st, cond, quarantineFilter{Day: a.Day}); err != nil {
		return nil, total, err
	}
	groups, err := s.groupDigestsUnlocked(ctx, cond, args, src, fmt.Sprintf("concat(toString(toUnixTimestamp(toStartOfInterval(received_at, INTERVAL %d MINUTE, 'UTC'))), '|', toString(%s))", coldtier.BlockMinutes, coldLiveCond))
	if err != nil {
		return nil, total, err
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []ackBlock
	for _, k := range keys {
		var unix int64
		var live int
		if _, err := fmt.Sscanf(k, "%d|%d", &unix, &live); err != nil {
			return nil, total, err
		}
		kind := coldtier.KindBlock
		if live != 0 {
			kind = coldtier.KindFinal
		}
		d := groups[k]
		if d.N == 0 {
			continue
		}
		out = append(out, ackBlock{Kind: kind, Block: time.Unix(unix, 0).UTC(), Day: a.Day, Rows: d.N, Digest: d})
		total = total.add(d)
	}
	return out, total, nil
}

// ackLockedDigest is the sum of the digests of the (log_id, received_at) pairs of the late files locked so far for this approval.
func (s *ColdTierService) ackLockedDigest(ctx context.Context, ackID int64) (tupleDigest, error) {
	rows, err := s.db().QueryContext(ctx, `SELECT tuple_digest FROM cold_late_completions WHERE ack_id = $1`, ackID)
	if err != nil {
		return tupleDigest{}, err
	}
	defer rows.Close()
	var sum tupleDigest
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return tupleDigest{}, err
		}
		d, ok := parseTupleDigest(t)
		if !ok {
			return tupleDigest{}, errLf("kilitlenen bir dilimin özeti kayıtta yok", "a locked slice has no recorded digest")
		}
		sum = sum.add(d)
	}
	return sum, rows.Err()
}

// ackExpireAfter: a pending (never started) approval request lapses by itself after this time; so that an old screen's approval does not hang for days and run later.
const ackExpireAfter = 24 * time.Hour

// expireAcks drops requests older than ackExpireAfter that never started.
func (s *ColdTierService) expireAcks(ctx context.Context) {
	tr, en := "onay isteği 24 saat içinde yürütülmedi ve düştü: ihlal hâlâ açıksa yeniden onaylayın", "the acknowledgement was not executed within 24 hours and expired: if the violation is still open, confirm again"
	rows, err := s.db().QueryContext(ctx, `UPDATE cold_late_acks SET status = 'expired', error = $2, error_en = $3, finished_at = $4 WHERE status = 'requested' AND requested_at < $1 RETURNING id, scope, day`,
		s.now().Add(-ackExpireAfter), tr, en, s.now().UTC())
	if err != nil {
		log.Printf("[coldtier] could not mark the expired approval requests: %v", err)
		return
	}
	type ex struct {
		id         int64
		scope, day string
	}
	var list []ex
	for rows.Next() {
		var x ex
		if rows.Scan(&x.id, &x.scope, &x.day) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	for _, x := range list {
		s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_late_completion_expired", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "warning",
			TargetType: "cold_late_ack", TargetID: strconv.FormatInt(x.id, 10), Details: map[string]any{"scope": x.scope, "day": strings.TrimSpace(x.day)}})
	}
}

// runAcks runs the approved (requested/running) completions. If a request errors it becomes 'failed' (the administrator can request again); other requests continue.
func (e *coldExporter) runAcks(ctx context.Context, deadline time.Time) error {
	s := e.s
	s.expireAcks(ctx)
	ids, err := func() ([]int64, error) {
		rows, err := s.db().QueryContext(ctx, `SELECT id FROM cold_late_acks WHERE status IN ('requested', 'running') ORDER BY id LIMIT 3`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			out = append(out, id)
		}
		return out, rows.Err()
	}()
	if err != nil {
		return err
	}
	var first error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.alive(ctx); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			break
		}
		a, err := s.loadAck(ctx, id)
		if err != nil {
			continue
		}
		_, _ = s.db().ExecContext(ctx, `UPDATE cold_late_acks SET status = 'running' WHERE id = $1`, id)
		done, err := e.runAck(ctx, a, deadline)
		if err != nil {
			if e.lostLock(ctx, err) {
				return err // the lock was lost: the request stays 'running', the new owner continues
			}
			l := locOfErr(err)
			_, _ = s.db().ExecContext(ctx, `UPDATE cold_late_acks SET status = 'failed', error = $2, error_en = $3, finished_at = $4 WHERE id = $1`, id, trunc(l.TR, 500), trunc(l.EN, 500), s.now().UTC())
			s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_late_completion_failed", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "high",
				TargetType: "cold_late_ack", TargetID: strconv.FormatInt(id, 10), Details: map[string]any{"error": l.EN, "scope": a.Scope, "day": a.Day}})
			if first == nil {
				first = wrapL(fmt.Sprintf("onaylı tamamlama %d başarısız: ", id), fmt.Sprintf("acknowledged completion %d failed: ", id), err)
			}
			continue
		}
		if done {
			var total int64
			_ = s.db().QueryRowContext(ctx, `SELECT coalesce(sum(rows), 0) FROM cold_late_completions WHERE ack_id = $1`, id).Scan(&total)
			_, _ = s.db().ExecContext(ctx, `UPDATE cold_late_acks SET status = 'done', rows = $2, finished_at = $3 WHERE id = $1`, id, total, s.now().UTC())
		}
	}
	return first
}

// runAck runs an approval; done=false: continues in the next round because of a time/slice limit or an ongoing write.
//
// First, WITHOUT writing ANYTHING, the digest of the scope's unlocked set is recomputed and compared with the approved digest (minus what this approval has already locked): a row swap
// or insert between the approval and the execution is rejected. Then before each slice the block's remaining set is again checked against this digest. The approved row count is shared among all the blocks of one run.
// When finished, the verification of the relevant days (and blocks) is refreshed immediately; if the violation is still open the request becomes "failed" not "done".
func (e *coldExporter) runAck(ctx context.Context, a *ColdLateAck, deadline time.Time) (bool, error) {
	s := e.s
	pinned, ok := parseTupleDigest(a.Digest)
	if !ok {
		return false, errL("bu onayın satır kümesi sabitlenmemiş (eski istek): ihlali yeniden doğrulayıp yeniden onaylayın", "this acknowledgement did not pin a row set (old request): re-verify the violation and confirm again")
	}
	already, err := s.ackLockedDigest(ctx, a.ID)
	if err != nil {
		return false, err
	}
	want := pinned.sub(already)
	blocks, total, err := e.ackScope(ctx, a)
	if err != nil {
		return false, err
	}
	if total.N > 0 && total != want {
		return false, errLf("kilitsiz satır kümesi onaylanan kümeyle aynı değil (şimdi %s, onaylanan %s): onaydan sonra satırlar değişti, hiçbir şey kilitlenmedi; ihlali yeniden doğrulayıp yeniden onaylayın",
			"the unlocked row set is not the approved one (now %s, approved %s): rows changed after the confirmation, nothing was locked; re-verify the violation and confirm again", total.String(), want.String())
	}
	if total.N == 0 {
		return e.finishAck(ctx, a) // the rows were locked in the meantime or left the hot table: there is nothing to write
	}
	budget := int64(total.N)
	floor, haveFloor, _ := s.coldPendingFloor(ctx)
	complete := true
	for i := range blocks {
		b := blocks[i]
		if haveFloor && !b.Block.Add(coldtier.BlockDur).Before(floor) {
			complete = false // its rows may still be arriving: continues when the write ends
			continue
		}
		expect := b.Digest
		res, err := e.healBlockOpts(ctx, lateScope{Kind: b.Kind, Block: b.Block, Day: b.Day}, healOpts{Mode: lateModeAcknowledged, AckID: a.ID, Actor: a.RequestedBy, Note: a.Note,
			Budget: &budget, Expect: &expect, Deadline: deadline})
		if err != nil {
			return false, err
		}
		if !res.Complete {
			complete = false
		}
		if time.Now().After(deadline) {
			complete = false
			break
		}
	}
	if !complete {
		return false, nil
	}
	return e.finishAck(ctx, a)
}

// finishAck immediately refreshes the verification of the days/blocks in the completed approval's scope; if the violation did not close it returns an error (the request does not become "done"). There is no block verification
// for an original block whose transfer record was deleted (purged): the day check closes it.
func (e *coldExporter) finishAck(ctx context.Context, a *ColdLateAck) (bool, error) {
	s := e.s
	days := map[string]bool{}
	if a.Scope == "day" {
		days[a.Day] = true
	}
	rows, err := s.db().QueryContext(ctx, `SELECT unnest(days) FROM cold_late_completions WHERE ack_id = $1`, a.ID)
	if err == nil {
		for rows.Next() {
			var d string
			if rows.Scan(&d) == nil {
				days[strings.TrimSpace(d)] = true
			}
		}
		rows.Close()
	}
	for d := range days {
		var st string
		if err := s.db().QueryRowContext(ctx, `SELECT status FROM cold_day_checks WHERE day = $1`, d).Scan(&st); err == nil && st == "violation" {
			e.recheckDay(ctx, d)
		}
	}
	if a.Scope == "block" {
		_, _ = s.db().ExecContext(ctx, `UPDATE cold_blocks SET heal_error = '', heal_error_en = '' WHERE block_start = $1 AND kind = $2`, a.BlockStart, a.Kind)
	}
	// If the violation in the scope is still open the approval has not finished its job.
	var still int64
	if a.Scope == "day" {
		_ = s.db().QueryRowContext(ctx, `SELECT count(*) FROM cold_day_checks WHERE day = $1 AND status = 'violation'`, a.Day).Scan(&still)
	} else {
		_ = s.db().QueryRowContext(ctx, `SELECT count(*) FROM cold_blocks WHERE block_start = $1 AND kind = $2 AND `+coldBlockViolationOpen, a.BlockStart, a.Kind).Scan(&still)
	}
	if still > 0 {
		return false, errL("tamamlama bitti ama ihlal hâlâ açık: kapsamda onaylanmamış başka bir fark var; ihlali yeniden doğrulayıp yeniden onaylayın",
			"the completion finished but the violation is still open: there is another difference in scope that was not approved; re-verify the violation and confirm again")
	}
	return true, nil
}

// ---- HTTP ----

// handleColdLateList returns the late-row records and approval requests (admin, auditor). ?day=YYYYMMDD the records for that day.
func (a *Assurance) handleColdLateList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	s := a.ColdTier
	if s.db() == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	var where, xwhere string
	var args, xargs []any
	if d := strings.TrimSpace(r.URL.Query().Get("day")); d != "" {
		if !dayRE.MatchString(d) {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz gün (YYYYMMDD)", "invalid day (YYYYMMDD)"))
			return
		}
		where, args = "days @> ARRAY[$1]::text[]", []any{d}
		xwhere, xargs = "day = $1", []any{d}
	}
	exc, exMore, xerr := s.exceptionList(r.Context(), xwhere, xargs, 500, true)
	if xerr != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, xerr)
		return
	}
	recs, err := s.lateRecords(r.Context(), where, args, 500)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	acks := []ColdLateAck{}
	rows, err := s.db().QueryContext(r.Context(), `SELECT id FROM cold_late_acks ORDER BY id DESC LIMIT 100`)
	if err == nil {
		var ids []int64
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		for _, id := range ids {
			if ak, err := s.loadAck(r.Context(), id); err == nil {
				acks = append(acks, *ak)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": recs, "acks": acks, "exceptions": exc, "exceptions_more": exMore, "window_minutes": int64(coldLateWindow / time.Minute)})
}

type coldLateCompleteInput struct {
	Scope        string `json:"scope"` // block | day
	BlockStart   string `json:"block_start"`
	Kind         string `json:"kind"`
	Day          string `json:"day"`
	ExpectedRows int64  `json:"expected_rows"`
	// ExpectedDigest: the row-set digest of the violation shown in the dialog (violations[].digest). It is MANDATORY and must be the same as the recorded digest: the approval pins the SET that was seen.
	ExpectedDigest string `json:"expected_digest"`
	Note           string `json:"note"`
}

// handleColdLateComplete is the "Complete the archive with N rows" approval (administrator only; a note is mandatory). The row count must match the count in the open violation exactly
// (the number shown in the dialog); the violation must be of a completable type (no deleted/changed rows). The background round does the job.
func (a *Assurance) handleColdLateComplete(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in coldLateCompleteInput
	if !decodeJSON(w, r, &in) {
		return
	}
	note := strings.TrimSpace(in.Note)
	if note == "" || len([]rune(note)) > 500 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("onay notu gerekli (en çok 500 karakter): bu satırlar neden arşive girmeli", "an acknowledgement note is required (at most 500 characters): why these rows belong in the archive"))
		return
	}
	if strings.TrimSpace(in.ExpectedDigest) == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("expected_digest zorunlu: iletişim kutusunda gösterilen ihlalin satır kümesi özeti", "expected_digest is required: the row-set digest of the violation shown in the dialog"))
		return
	}
	s := a.ColdTier
	if s.db() == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	ctx := r.Context()
	ov, status, msg := s.openViolationFor(ctx, in.Scope, in.BlockStart, in.Kind, in.Day)
	if status != 0 {
		writeJSONErrorLoc(w, status, msg)
		return
	}
	v := ov.V
	if v.Missing != 0 || v.Modified != 0 || v.Extra <= 0 {
		writeJSONErrorLoc(w, http.StatusUnprocessableEntity, L("bu ihlalde silinmiş ya da değiştirilmiş satır var; arşiv bu yolla tamamlanamaz (yalnız sonradan eklenmiş satırlar)", "this violation includes deleted or modified rows; the archive cannot be completed this way (only later-added rows)"))
		return
	}
	if v.Digest == "" {
		writeJSONErrorLoc(w, http.StatusConflict, L("ihlalin satır kümesi kayıtlı değil (eski kayıt): önce doğrulamayı yenileyin", "the violation has no recorded row set (old record): run the verification again first"))
		return
	}
	if in.ExpectedDigest != v.Digest {
		writeJSONErrorLoc(w, http.StatusConflict, L("özet uyuşmuyor: ihlalin satır kümesi, gösterilenden farklı; sayfayı yenileyip yeniden onaylayın", "digest mismatch: the violation's row set differs from the one shown; reload and confirm again"))
		return
	}
	if in.ExpectedRows != v.Extra {
		writeJSONErrorLoc(w, http.StatusConflict, L(fmt.Sprintf("satır sayısı uyuşmuyor: ihlal şimdi %s satır gösteriyor, %s değil: sayfayı yenileyip yeniden onaylayın", nTR(v.Extra), nTR(in.ExpectedRows)),
			fmt.Sprintf("row count mismatch: the violation now shows %s, not %s: reload and confirm again", enCount(v.Extra, "row", "rows"), nEN(in.ExpectedRows))))
		return
	}
	// A completion and a "Seal without N rows" decision cannot wait together for the same day/block: the check and the insert are done in a SINGLE transaction under a single advisory lock (L2; the block and day scopes
	// are checked against each other through event days). A second pending request for the same scope: the partial unique index (uq_cold_late_acks_pending) also rejects it atomically.
	kind, day, blockStart := ov.Kind, ov.Day, any(nil)
	if !ov.Block.IsZero() {
		blockStart = ov.Block
	}
	scopeKey := ov.ScopeKey
	var id int64
	conflict, err := s.insertDecisionExclusive(ctx, scopeKey, "", decisionDays(ov), "ack", func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO cold_late_acks (scope, block_start, kind, day, expected_rows, requested_by, note, digest, scope_key, days) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
			in.Scope, blockStart, kindOrBlk(kind), day, v.Extra, u.Username, note, v.Digest, scopeKey, pq.Array(decisionDays(ov))).Scan(&id)
	})
	if conflict != "" {
		writeJSONErrorLoc(w, http.StatusConflict, L("bu gün/blok için 'bu satırlar olmadan mühürle' kararı bekliyor ("+conflict+"): iki karar birlikte verilemez", "a 'seal without these rows' decision is pending for this day/block ("+conflict+"): the two decisions cannot be pending together"))
		return
	}
	if err != nil {
		var pe *pq.Error
		if errors.As(err, &pe) && pe.Code == "23505" {
			writeJSONErrorLoc(w, http.StatusConflict, L("bu ihlal için onay zaten bekliyor", "an acknowledgement for this violation is already pending"))
			return
		}
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatIntegrity, "cold_late_completion_requested", "success", "cold_late_ack", strconv.FormatInt(id, 10),
		map[string]any{"scope": in.Scope, "block_start": in.BlockStart, "kind": kind, "day": day, "rows": v.Extra, "digest": v.Digest, "note": note})
	a.invalidateCold()
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "status": "requested", "rows": v.Extra})
}

func kindOrBlk(k string) string {
	if k == "" {
		return coldtier.KindBlock
	}
	return k
}

// ackStatusFor is the status of the last approval request for an open violation ("" if none): the state and the error (Turkish, English).
func (s *ColdTierService) ackStatusFor(ctx context.Context, v ColdViolation) (status, msg, msgEN string) {
	var err error
	if v.Kind == "day" {
		err = s.db().QueryRowContext(ctx, `SELECT status, error, error_en FROM cold_late_acks WHERE scope = 'day' AND day = $1 AND status <> 'done' ORDER BY id DESC LIMIT 1`, v.BlockStart.UTC().Format("20060102")).Scan(&status, &msg, &msgEN)
	} else {
		err = s.db().QueryRowContext(ctx, `SELECT status, error, error_en FROM cold_late_acks WHERE scope = 'block' AND block_start = $1 AND kind = $2 AND status <> 'done' ORDER BY id DESC LIMIT 1`, v.BlockStart, v.Kind).Scan(&status, &msg, &msgEN)
	}
	if err != nil {
		return "", "", ""
	}
	if msgEN == "" {
		msgEN = msg
	}
	return status, msg, msgEN
}

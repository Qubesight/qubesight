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
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/humantime"
)

// LOCKED QUARANTINE (2.0.138, third independent review F1/F3/F4). This file is the whole quarantine path; the HTTP endpoints are in coldtier_quarantine_http.go. Design and principles:
// docs/IMMUTABLE_ARCHIVE.md "Locked quarantine".
//
// A "Seal without N rows" decision NEVER loses the rows. The unlocked rows that were decided on are written to a separate object in the locked store that is NOT mixed into
// the archive record (daily files, blocks, late-row files): late-exceptions/v1/<id>/rows.parquet (rows-2.parquet ... in a multi-slice set) + manifest.json (the persistent decision record). The rule:
//
//  1. A decision is VALID only while the record (manifest) AND all the quarantine files are locked (state = 'sealed'). A pending decision, a decision (refused) whose set changed before sealing and 089's
//     quarantine-less (legacy) decision make no row "known" in verification; if it cannot be written to the locked store the decision is not valid and the day/month waits.
//  2. Verification counts the (log_id, received_at, content) triples in quarantine as "known, excluded" (coldtier_quarantine.go condWithQuarantine): a hot row that is in neither the archive nor
//     the quarantine is an open violation. Even if a row in quarantine leaves the hot table (merge, partition drop) the quarantine stays. If the set shrinks/grows only the DIFFERENCE is a violation.
//  3. Quarantine is NOT an archive record: restore, report, query, catalog do not load it by default; only an administrator downloads it (it is written to the audit trail).
//  4. A hot month is dropped only if every hot row is in the archive OR in sealed quarantine; for the days that have a decision this is re-proven row by row before dropping (hotDropQuarantineCheck).

const quarantinePrefix = "late-exceptions/v1/"

// Decision states (cold_late_exceptions.state).
const (
	exStateLegacy  = "legacy"  // 089: a decision without quarantine (invalid)
	exStatePending = "pending" // the decision was made, the quarantine is not yet locked (invalid)
	exStateSealed  = "sealed"  // the record and quarantine are locked (valid)
	exStateRefused = "refused" // the row set changed before sealing (invalid)
	// exStateWithdrawn: the administrator withdrew a pending (or invalid: legacy / refused) decision (fourth review M2). No row is excluded; it leaves the month block; the record (who, when,
	// why) stays. A sealed decision CANNOT be withdrawn (locked quarantine cannot be deleted; when the rows are taken into the archive it becomes "superseded").
	exStateWithdrawn = "withdrawn"
)

// coldDecisionBackoff: the shortest time before a failed decision (could not be put into quarantine) is retried (from tried_at; fourth review M2: retrying every minute turns the error into noise).
var coldDecisionBackoff = 10 * time.Minute

// ColdQuarantineFile is a locked quarantine file.
type ColdQuarantineFile struct {
	Key  string `json:"key"`
	Rows int64  `json:"rows"`
	Part int    `json:"part"` // 1'den (indirme ucunda ?part=)
	// Version: the id of the object version written when sealing (the original version); ReadVersion: the version being read now (the topmost). If the topmost version is not one of these (written over /
	// hidden) the maintenance round copies the original version to the top again; verification and dropping first verify this match, download reads the original version (fourth review M4).
	Version     string `json:"version,omitempty"`
	ReadVersion string `json:"read_version,omitempty"`
}

// ColdLateException is a "Seal without N rows" decision (persistent record).
type ColdLateException struct {
	ID         int64     `json:"id"`
	Scope      string    `json:"scope"` // day | block
	Day        string    `json:"day,omitempty"`
	BlockStart time.Time `json:"block_start,omitzero"`
	Kind       string    `json:"kind,omitempty"` // scope=block: blk | fin
	Rows       int64     `json:"rows"`
	// Digest: the digest (count:sum:xor) of the unlocked row set the decision pins; from the (log_id, received_at, CONTENT) triples.
	Digest    string    `json:"digest"`
	DecidedBy string    `json:"decided_by"`
	DecidedAt time.Time `json:"decided_at"`
	Note      string    `json:"note"`
	State     string    `json:"state"`  // legacy | pending | sealed | refused
	Sealed    bool      `json:"sealed"` // the record and quarantine are locked: the decision is valid
	// Superseded: all the rows in quarantine were later taken into the archive; the decision stays in the record but does not say "not in the archive".
	Superseded     bool       `json:"superseded"`
	SupersededAt   *time.Time `json:"superseded_at,omitempty"`
	SupersededNote string     `json:"superseded_note,omitempty"`
	// SupersededNoteEN: the English of the same note (fourth review L6: the note used to be written only in English).
	SupersededNoteEN string               `json:"superseded_note_en,omitempty"`
	SealedAt         *time.Time           `json:"sealed_at,omitempty"`
	Files            []ColdQuarantineFile `json:"files"`
	Manifest         string               `json:"manifest_key,omitempty"` // the decision record in the locked store
	Days             []string             `json:"days,omitempty"`
	Error            string               `json:"error,omitempty"`
	ErrorEN          string               `json:"error_en,omitempty"`
	Violation        *ColdViolation       `json:"violation,omitempty"`
	// TriedAt: the last (failed) attempt; the next attempt after coldDecisionBackoff. WithdrawnAt/By/Note: the withdrawal record.
	TriedAt       *time.Time `json:"tried_at,omitempty"`
	RetryAfter    *time.Time `json:"retry_after,omitempty"`
	WithdrawnAt   *time.Time `json:"withdrawn_at,omitempty"`
	WithdrawnBy   string     `json:"withdrawn_by,omitempty"`
	WithdrawnNote string     `json:"withdrawn_note,omitempty"`
	// Withdrawable: the administrator can withdraw this decision (pending, legacy or refused).
	Withdrawable bool `json:"withdrawable"`
	// ManifestVersion / ManifestReadVersion: the pinned version of the record object (PostgreSQL).
	ManifestVersion     string `json:"manifest_version,omitempty"`
	ManifestReadVersion string `json:"manifest_read_version,omitempty"`
}

// Active: the decision is valid and holds in the record rows that are not in the archive.
func (x ColdLateException) Active() bool { return x.Sealed && !x.Superseded }

const exceptionCols = `id, scope, trim(day), block_start, kind, rows, digest, decided_by, decided_at, note, state, sealed_at, superseded_at, superseded_note, files, manifest_key, days, last_error, last_error_en, violation, tried_at, withdrawn_at, withdrawn_by, withdrawn_note, manifest_version, manifest_read_version`

func scanException(rows interface{ Scan(...any) error }, withViolation bool) (ColdLateException, error) {
	var x ColdLateException
	var bs, sealed, sup, tried, wd sql.NullTime
	var files, raw []byte
	var days pq.StringArray
	if err := rows.Scan(&x.ID, &x.Scope, &x.Day, &bs, &x.Kind, &x.Rows, &x.Digest, &x.DecidedBy, &x.DecidedAt, &x.Note, &x.State, &sealed, &sup, &x.SupersededNote, &files, &x.Manifest, &days, &x.Error, &x.ErrorEN, &raw, &tried, &wd, &x.WithdrawnBy, &x.WithdrawnNote, &x.ManifestVersion, &x.ManifestReadVersion); err != nil {
		return x, err
	}
	if tried.Valid {
		t := tried.Time.UTC()
		x.TriedAt = &t
		if x.State == exStatePending {
			ra := t.Add(coldDecisionBackoff)
			x.RetryAfter = &ra
		}
	}
	if wd.Valid {
		t := wd.Time.UTC()
		x.WithdrawnAt = &t
	}
	switch x.SupersededNote {
	case supersedeNoteEN: // the older build's note, English only
		x.SupersededNote, x.SupersededNoteEN = supersedeNoteTR, supersedeNoteEN
	case supersedeNoteTR:
		x.SupersededNoteEN = supersedeNoteEN
	}
	x.Withdrawable = x.State == exStatePending || x.State == exStateLegacy || x.State == exStateRefused
	x.DecidedAt = x.DecidedAt.UTC()
	if bs.Valid {
		x.BlockStart = bs.Time.UTC()
	}
	if sealed.Valid {
		t := sealed.Time.UTC()
		x.SealedAt = &t
	}
	if sup.Valid {
		t := sup.Time.UTC()
		x.SupersededAt, x.Superseded = &t, true
	}
	x.Sealed = x.State == exStateSealed
	x.Files, x.Days = []ColdQuarantineFile{}, []string(days)
	_ = json.Unmarshal(files, &x.Files)
	if x.Files == nil {
		x.Files = []ColdQuarantineFile{}
	}
	if withViolation {
		var v ColdViolation
		if json.Unmarshal(raw, &v) == nil {
			x.Violation = &v
		}
	}
	return x, nil
}

func (s *ColdTierService) lateExceptions(ctx context.Context, where string, args []any, limit int, withViolation bool) ([]ColdLateException, error) {
	return s.lateExceptionsOrdered(ctx, where, args, limit, withViolation, false)
}

// lateExceptionsOrdered: if oldestFirst=true the OLDEST decision first (quarantine order; fourth review L6: taking the newest 20 would starve the old ones).
func (s *ColdTierService) lateExceptionsOrdered(ctx context.Context, where string, args []any, limit int, withViolation, oldestFirst bool) ([]ColdLateException, error) {
	q := `SELECT ` + exceptionCols + ` FROM cold_late_exceptions`
	if where != "" {
		q += " WHERE " + where
	}
	if oldestFirst {
		q += fmt.Sprintf(" ORDER BY decided_at ASC, id ASC LIMIT %d", limit)
	} else {
		q += fmt.Sprintf(" ORDER BY decided_at DESC, id DESC LIMIT %d", limit)
	}
	rows, err := s.db().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ColdLateException{}
	for rows.Next() {
		x, err := scanException(rows, withViolation)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// ColdExceptionTotals are the totals of the decisions (status and evidence pack). Active*: valid (sealed) and not superseded; Superseded*: the rows were later taken into the archive; Pending*: the decision was
// made but the quarantine is not yet locked (invalid); Legacy: 089's quarantine-less decisions (invalid).
type ColdExceptionTotals struct {
	Total            int64 `json:"total"`
	ActiveCount      int64 `json:"active_count"`
	ActiveRows       int64 `json:"active_rows"`
	SupersededCount  int64 `json:"superseded_count"`
	SupersededRows   int64 `json:"superseded_rows"`
	PendingCount     int64 `json:"pending_count"`
	PendingRows      int64 `json:"pending_rows"`
	InvalidCount     int64 `json:"invalid_count"` // legacy + refused
	WithdrawnCount   int64 `json:"withdrawn_count"`
	QuarantinedFiles int64 `json:"quarantined_files"`
}

func (s *ColdTierService) exceptionTotals(ctx context.Context) ColdExceptionTotals {
	var t ColdExceptionTotals
	if s.db() == nil {
		return t
	}
	_ = s.db().QueryRowContext(ctx, `SELECT count(*),
		count(*) FILTER (WHERE state = 'sealed' AND superseded_at IS NULL), coalesce(sum(rows) FILTER (WHERE state = 'sealed' AND superseded_at IS NULL), 0),
		count(*) FILTER (WHERE state = 'sealed' AND superseded_at IS NOT NULL), coalesce(sum(rows) FILTER (WHERE state = 'sealed' AND superseded_at IS NOT NULL), 0),
		count(*) FILTER (WHERE state = 'pending'), coalesce(sum(rows) FILTER (WHERE state = 'pending'), 0),
		count(*) FILTER (WHERE state IN ('legacy', 'refused')),
		coalesce(sum(jsonb_array_length(files)) FILTER (WHERE state = 'sealed'), 0),
		count(*) FILTER (WHERE state = 'withdrawn')
		FROM cold_late_exceptions`).Scan(&t.Total, &t.ActiveCount, &t.ActiveRows, &t.SupersededCount, &t.SupersededRows, &t.PendingCount, &t.PendingRows, &t.InvalidCount, &t.QuarantinedFiles, &t.WithdrawnCount)
	return t
}

// exceptionList returns ALL the decisions (at most limit) for the status/evidence pack; if the limit is exceeded the remaining count (more) is given EXACTLY.
func (s *ColdTierService) exceptionList(ctx context.Context, where string, args []any, limit int, withViolation bool) (list []ColdLateException, more int64, err error) {
	list, err = s.lateExceptions(ctx, where, args, limit, withViolation)
	if err != nil {
		return nil, 0, err
	}
	q := `SELECT count(*) FROM cold_late_exceptions`
	if where != "" {
		q += " WHERE " + where
	}
	var total int64
	if err := s.db().QueryRowContext(ctx, q, args...).Scan(&total); err != nil {
		return list, 0, err
	}
	if more = total - int64(len(list)); more < 0 {
		more = 0
	}
	return list, more, nil
}

// ---- anahtarlar ve nesne ----

func quarantineDir(id int64) string { return quarantinePrefix + strconv.FormatInt(id, 10) + "/" }

// quarantineFileKey is the decision's part. (from 1) quarantine file: the first is rows.parquet.
func quarantineFileKey(id int64, part int) string {
	if part <= 1 {
		return quarantineDir(id) + "rows.parquet"
	}
	return fmt.Sprintf("%srows-%d.parquet", quarantineDir(id), part)
}

func quarantineManifestKey(id int64) string { return quarantineDir(id) + "manifest.json" }

// quarantineManifest is the persistent decision record in the locked store (including the definition of the quarantine files).
type quarantineManifest struct {
	Version    int                  `json:"version"`
	Kind       string               `json:"kind"` // quarantine
	ID         int64                `json:"id"`
	Scope      string               `json:"scope"`
	Day        string               `json:"day,omitempty"`
	BlockStart time.Time            `json:"block_start,omitzero"`
	BlockKind  string               `json:"block_kind,omitempty"`
	Rows       int64                `json:"rows"`
	Digest     string               `json:"digest"`
	DecidedBy  string               `json:"decided_by"`
	DecidedAt  time.Time            `json:"decided_at"`
	Note       string               `json:"note"`
	Violation  *ColdViolation       `json:"violation,omitempty"`
	Files      []ColdQuarantineFile `json:"files"`
	Days       []string             `json:"days"`
	RecvMin    time.Time            `json:"received_min"`
	RecvMax    time.Time            `json:"received_max"`
	Columns    []string             `json:"columns"`
	SealedAt   time.Time            `json:"sealed_at"`
	Product    string               `json:"product_version"`
}

// ---- the quarantine scope of verification ----

// quarantineFilter selects which quarantine objects count as "known" in a comparison scope: Day (event day) and/or the received_at range [From, To).
type quarantineFilter struct {
	Day      string
	From, To time.Time
}

// quarantineKeys are the keys of the SEALED and not superseded quarantine files that fall in the scope (nil if none). Quarantine is small: read as a single part, unsliced.
func (s *ColdTierService) quarantineKeys(ctx context.Context, f quarantineFilter) ([]string, error) {
	objs, err := s.quarantineObjects(ctx, f)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(objs))
	for i, o := range objs {
		keys[i] = o.Key
	}
	sort.Strings(keys)
	return keys, nil
}

// quarantineObjects is quarantineKeys with version information.
func (s *ColdTierService) quarantineObjects(ctx context.Context, f quarantineFilter) ([]ColdQuarantineFile, error) {
	where, args := []string{"state = 'sealed'", "superseded_at IS NULL"}, []any{}
	if f.Day != "" {
		args = append(args, f.Day)
		where = append(where, fmt.Sprintf("days @> ARRAY[$%d]::text[]", len(args)))
	}
	if !f.From.IsZero() && !f.To.IsZero() {
		args = append(args, f.From.UTC(), f.To.UTC())
		where = append(where, fmt.Sprintf("recv_min < $%d AND recv_max >= $%d", len(args), len(args)-1))
	}
	rows, err := s.db().QueryContext(ctx, `SELECT files FROM cold_late_exceptions WHERE `+strings.Join(where, " AND ")+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ColdQuarantineFile
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var fs []ColdQuarantineFile
		if json.Unmarshal(raw, &fs) == nil {
			out = append(out, fs...)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, rows.Err()
}

// checkQuarantinePins verifies that the topmost version of the quarantine files is the version pinned when sealing (fourth review M4). A file hidden with a delete marker or written over
// with a new version errors here: verification falls into ERROR (not counted as a violation but not called "ok" either) and the month is not dropped. Records whose version is not pinned (old) pass until the maintenance round pins them.
func checkQuarantinePins(ctx context.Context, st *coldtier.Store, objs []ColdQuarantineFile) error {
	for _, o := range objs {
		if o.Version == "" {
			continue
		}
		lv, err := st.LatestVersion(ctx, o.Key)
		if err != nil {
			return wrapL("karantina dosyası okunamıyor (silme işaretiyle gizlenmiş ya da silinmiş olabilir): "+o.Key+": ", "a quarantine file cannot be read (it may be hidden by a delete marker or removed): "+o.Key+": ", err)
		}
		if lv != o.Version && lv != o.ReadVersion {
			return errLf("karantina dosyasının üstüne yeni bir sürüm yazılmış (%s: şimdi %s, mühürlenen %s): bakım turu asıl sürümü geri getirene dek doğrulama ve düşürme durur",
				"a new version was written over a quarantine file (%s: now %s, sealed %s): verification and dropping stop until the maintenance round restores the original version", o.Key, lv, o.Version)
		}
	}
	return nil
}

// condWithQuarantine appends to the end of the hot-side condition the clause "excluding rows whose (log_id, received_at, content) is in sealed quarantine" (cond does not change if there is no quarantine).
// So verification, the pre-seal comparison, approval and completion use the SAME known set: a row in quarantine is neither counted as a violation nor rewritten to the archive; a row
// whose content changed (the same identity, different content) does not match the one in quarantine and stays an open violation. The quarantine files are read with the table's CURRENT columns (a column added later with its default).
func (s *ColdTierService) condWithQuarantine(ctx context.Context, st *coldtier.Store, cond string, f quarantineFilter) (string, error) {
	if st == nil {
		return cond, nil
	}
	objs, err := s.quarantineObjects(ctx, f)
	if err != nil || len(objs) == 0 {
		return cond, err
	}
	if err := checkQuarantinePins(ctx, st, objs); err != nil {
		return "", err
	}
	keys := make([]string, len(objs))
	for i, o := range objs {
		keys[i] = o.Key
	}
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return "", err
	}
	patterns := keys
	if len(keys) > 200 {
		rels := make([]string, len(keys))
		for i, k := range keys {
			rels[i] = strings.TrimSuffix(strings.TrimPrefix(k, quarantinePrefix), ".parquet")
		}
		patterns = []string{coldtier.BraceKeys(quarantinePrefix, rels, ".parquet")}
	}
	h := coldRowHash(cols)
	return cond + "\n AND (toUUID(log_id), received_at, " + h + ") NOT IN (SELECT toUUID(log_id), received_at, " + h + " FROM " + coldUnionSource(st, patterns, cols) + " SETTINGS " + coldParquetLoose + ")", nil
}

// exceptionIDsCovering are the ids of the valid (sealed, not superseded) decisions that cover the day (for the detail text).
func (s *ColdTierService) exceptionIDsCovering(ctx context.Context, day string) string {
	rows, err := s.db().QueryContext(ctx, `SELECT id FROM cold_late_exceptions WHERE state = 'sealed' AND superseded_at IS NULL AND days @> ARRAY[$1]::text[] ORDER BY id LIMIT 20`, day)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, strconv.FormatInt(id, 10))
		}
	}
	return strings.Join(ids, ", #")
}

// dayScopeCond is the condition of an event day's (UTC) transferred hot rows: stamped that day and arrived before the transfer boundary. Verification, pre-seal, approval and decision use the SAME scope.
func (s *ColdTierService) dayScopeCond(ctx context.Context, day string) (string, []any, error) {
	dayStart, err := time.ParseInLocation("20060102", day, time.UTC)
	if err != nil {
		return "", nil, err
	}
	blkT, finT := s.exportedThrough(ctx)
	cond := "sql_timestamp >= ? AND sql_timestamp < ? AND ((NOT (" + coldLiveCond + ") AND received_at < ?) OR ((" + coldLiveCond + ") AND received_at < ?))"
	return cond, []any{dayStart, dayStart.Add(24 * time.Hour), blkT, finT}, nil
}

// ---- locking the decision (runner) ----

// sealPendingExceptions writes the rows of pending decisions to the locked quarantine and makes the decision valid. Each decision is tried separately: if one fails (e.g. the store is unreachable) the decision
// stays PENDING (no row is excluded), the error is written to the record and retried in the next round. The first error returns.
func (e *coldExporter) sealPendingExceptions(ctx context.Context) error {
	// The OLDEST pending decision first (L6); one whose last attempt is newer than the backoff (coldDecisionBackoff) is skipped (M2): the error is not retried every minute and makes no noise.
	xs, err := e.s.lateExceptionsOrdered(ctx, "state = 'pending' AND (tried_at IS NULL OR tried_at <= $1)", []any{e.s.now().UTC().Add(-coldDecisionBackoff)}, 20, true, true)
	if err != nil {
		return err
	}
	var first error
	for _, x := range xs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.alive(ctx); err != nil {
			return err
		}
		if err := e.sealOneException(ctx, x); err != nil {
			if e.lostLock(ctx, err) {
				return err
			}
			werr := wrapL(fmt.Sprintf("karar #%d karantinaya alınamadı: ", x.ID), fmt.Sprintf("decision #%d could not be quarantined: ", x.ID), err)
			l := locOfErr(werr)
			_, _ = e.s.db().ExecContext(ctx, `UPDATE cold_late_exceptions SET tried_at = $2, last_error = $3, last_error_en = $4 WHERE id = $1`, x.ID, e.s.now().UTC(), trunc(l.TR, 500), trunc(l.EN, 500))
			log.Printf("[coldtier] decision #%d could not be quarantined (the decision is not in effect, pending): %v", x.ID, err)
			if first == nil {
				first = werr
			}
		}
	}
	return first
}

// exceptionScope is the scope of a decision's unlocked row set: the hot-side condition (excluding existing quarantine), the locked archive source and the locked-side estimate.
type exceptionScope struct {
	Cond string
	Args []any
	Src  string
	Ctx  context.Context
}

func (e *coldExporter) exceptionScope(ctx context.Context, x ColdLateException) (exceptionScope, error) {
	s := e.s
	switch x.Scope {
	case "day":
		cond, args, err := s.dayScopeCond(ctx, x.Day)
		if err != nil {
			return exceptionScope{}, err
		}
		files, err := s.coldDayFiles(ctx, x.Day, x.Day, nil)
		if err != nil {
			return exceptionScope{}, err
		}
		if cond, err = s.condWithQuarantine(ctx, e.st, cond, quarantineFilter{Day: x.Day}); err != nil {
			return exceptionScope{}, err
		}
		return exceptionScope{Cond: cond, Args: args, Src: coldUnionSource(e.st, files, e.cols), Ctx: ctx}, nil
	case "block":
		sc := lateScope{Kind: x.Kind, Block: x.BlockStart.UTC()}
		oc := e.origCols(ctx, sc)
		cond, args, _, hotDays, err := s.blockScopeCond(ctx, e.st, sc)
		if err != nil {
			return exceptionScope{}, err
		}
		src, err := s.lockedSourceFor(ctx, e.st, sc, hotDays, oc)
		if err != nil {
			return exceptionScope{}, err
		}
		return exceptionScope{Cond: cond, Args: args, Src: src, Ctx: withLockedRows(ctx, s.familyRows(ctx, sc))}, nil
	}
	return exceptionScope{}, errLf("bilinmeyen karar kapsamı %q", "unknown decision scope %q", x.Scope)
}

// sealOneException locks a pending decision. The order (if cut short every step is safely retried):
//  1. the unlocked set's digest is recomputed and compared with the digest the decision pinned (CONTENT included); if different the decision is REFUSED (nothing is written)
//  2. the rows are written to the quarantine files, read back and their digest must equal the decision's
//  3. the manifest (persistent record) is written  4. the lock of the manifest and all the files is extended to ColdYears years and verified  5. the decision becomes "sealed" with a single UPDATE.
//
// If the manifest already exists (after a crash) the files are not rewritten: the files are verified against the digest in the manifest and the lock is completed.
func (e *coldExporter) sealOneException(ctx context.Context, x ColdLateException) error {
	s := e.s
	mkey := quarantineManifestKey(x.ID)
	pinned, ok := parseTupleDigest(x.Digest)
	if !ok {
		return e.refuseException(ctx, x, errL("kararın satır kümesi sabitlenmemiş", "the decision did not pin a row set"))
	}
	var prev quarantineManifest
	found, err := e.st.GetJSON(ctx, mkey, &prev)
	if err != nil {
		return err
	}
	var man quarantineManifest
	if found {
		if prev.ID != x.ID || prev.Digest != x.Digest || prev.Kind != "quarantine" {
			// ANOTHER decision with the same id is sealed in the locked store (PostgreSQL returned from an old backup and the id was reused; fourth review M2). The pending decision excludes nothing:
			// it is moved to a new id (the decision in the store comes back through the catalog with its own id) and sealed with that id in the next round. It does not error every minute.
			return e.rekeyCollidingPending(ctx, x, prev)
		}
		if err := e.verifyQuarantineFiles(ctx, prev.Files, pinned); err != nil {
			if errors.Is(err, errQuarantineMismatch) {
				// A manifest written with the same id and digest exists but the files' content is not the same as the decision's (cannot be written over): the decision can never be sealed, it does not error forever; it is REFUSED,
				// the administrator decides again (new id).
				return e.refuseException(ctx, x, err)
			}
			return err
		}
		man = prev
		if err := e.pinFileVersions(ctx, man.Files); err != nil { // an old record: if the version is not pinned it is pinned now
			return err
		}
	} else {
		sc, err := e.exceptionScope(ctx, x)
		if err != nil {
			return err
		}
		stats, err := s.unlockedStats(sc.Ctx, sc.Cond, sc.Args, sc.Src)
		if err != nil {
			return err
		}
		if stats.tupleDigest != pinned {
			return e.refuseException(ctx, x, errLf("satır kümesi karardan sonra değişti (şimdi %s, karar %s): satırlar değişti, hiçbir şey karantinaya alınmadı; ihlali yeniden doğrulayıp yeniden karar verin",
				"the row set changed after the decision (now %s, decided %s): rows changed, nothing was quarantined; re-verify the violation and decide again", stats.String(), x.Digest))
		}
		files, err := e.writeQuarantineFiles(ctx, x, sc)
		if err != nil {
			return err
		}
		if err := e.verifyQuarantineFiles(ctx, files, pinned); err != nil {
			return err
		}
		if err := e.pinFileVersions(ctx, files); err != nil {
			return err
		}
		recvMin, recvMax, days, err := e.quarantineExtent(ctx, files)
		if err != nil {
			return err
		}
		colNames := make([]string, len(e.cols))
		for i, c := range e.cols {
			colNames[i] = c.Name + ":" + c.Type
		}
		man = quarantineManifest{Version: 1, Kind: "quarantine", ID: x.ID, Scope: x.Scope, Day: x.Day, BlockStart: x.BlockStart, BlockKind: x.Kind, Rows: int64(pinned.N), Digest: x.Digest,
			DecidedBy: x.DecidedBy, DecidedAt: x.DecidedAt, Note: x.Note, Violation: x.Violation, Files: files, Days: days, RecvMin: recvMin, RecvMax: recvMax, Columns: colNames,
			SealedAt: s.now().UTC(), Product: runningVersion()}
		if err := e.alive(ctx); err != nil {
			return err
		}
		if err := lateHook("quarantine-manifest"); err != nil {
			return err
		}
		if err := e.st.PutJSON(ctx, mkey, man); err != nil {
			return wrapL("karar kaydı (manifest) kilitli depoya yazılamadı: ", "the decision record (manifest) could not be written to the locked store: ", err)
		}
	}
	// The lock of the record AND the quarantine files is extended and verified: a decision that is not locked does not count as valid.
	if err := e.alive(ctx); err != nil {
		return err
	}
	if err := lateHook("quarantine-lock"); err != nil {
		return err
	}
	keys := []string{mkey}
	for _, f := range man.Files {
		keys = append(keys, f.Key)
	}
	// The lock target is the same as the daily files' (ColdYears): "any date in the future" is not enough (L3). The target is computed BEFORE extending; the lock of the object's PINNED version must
	// be equal to it or later.
	target := e.cfg.DailyRetainUntil(time.Now())
	for _, k := range keys {
		if err := e.extendRecordLock(ctx, k); err != nil {
			return wrapL("karantina nesnesinin kilidi uzatılamadı ("+k+"): ", "the lock of a quarantine object could not be extended ("+k+"): ", err)
		}
		ver := ""
		for _, f := range man.Files {
			if f.Key == k {
				ver = f.Version
			}
		}
		if mode, until, err := e.st.RetentionOf(ctx, k, ver); err != nil || mode == "" || until.Before(target) {
			return errLfLang("karantina nesnesinin kilidi hedeften (%s) kısa ya da yok (%s)", []any{humantime.Date(target.UTC(), "tr"), k},
				"a quarantine object's lock is missing or shorter than the target (%s) (%s)", []any{humantime.Date(target.UTC(), "en"), k})
		}
	}
	mver, err := e.st.LatestVersion(ctx, mkey)
	if err != nil {
		return wrapL("karar kaydının sürümü okunamadı: ", "the decision record's version could not be read: ", err)
	}
	fj, _ := json.Marshal(man.Files)
	res, err := s.db().ExecContext(ctx, `UPDATE cold_late_exceptions SET state = 'sealed', sealed_at = NOW(), object_key = $2, manifest_key = $2, files = $3::jsonb, days = $4, recv_min = $5, recv_max = $6,
		last_error = '', last_error_en = '', tried_at = $7, manifest_version = $8, manifest_read_version = $8 WHERE id = $1 AND state = 'pending'`, x.ID, mkey, string(fj), pq.Array(man.Days), man.RecvMin.UTC(), man.RecvMax.UTC(), s.now().UTC(), mver)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		log.Printf("[coldtier] decision #%d (%s %s%s): %d rows moved to locked quarantine and the decision took effect (%s)", x.ID, x.Scope, x.Day, x.BlockStart.Format(time.RFC3339), man.Rows, mkey)
		s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_late_quarantine_sealed", Actor: x.DecidedBy, ActorRole: "admin", AuthMethod: "session", Severity: "high",
			TargetType: "cold_late_exception", TargetID: strconv.FormatInt(x.ID, 10), Details: map[string]any{"rows": man.Rows, "digest": man.Digest, "files": len(man.Files), "manifest": mkey, "scope": x.Scope, "day": x.Day}})
		s.withdrawSupersededLegacy(ctx, x)
		switch x.Scope {
		case "day":
			_, _ = s.db().ExecContext(ctx, `UPDATE cold_day_checks SET heal_tried_at = NULL WHERE day = $1`, x.Day)
		case "block":
			_, _ = s.db().ExecContext(ctx, `UPDATE cold_blocks SET heal_tried_at = NULL WHERE block_start = $1 AND kind = $2`, x.BlockStart, x.Kind)
		}
		s.a.invalidateCold()
	}
	return nil
}

// refuseException marks the decision as refused (no row is excluded) and writes the reason to the record.
func (e *coldExporter) refuseException(ctx context.Context, x ColdLateException, why error) error {
	l := locOfErr(why)
	_, err := e.s.db().ExecContext(ctx, `UPDATE cold_late_exceptions SET state = 'refused', tried_at = $2, last_error = $3, last_error_en = $4 WHERE id = $1 AND state = 'pending'`,
		x.ID, e.s.now().UTC(), trunc(l.TR, 500), trunc(l.EN, 500))
	if err != nil {
		return err
	}
	e.s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_late_quarantine_refused", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "warning",
		TargetType: "cold_late_exception", TargetID: strconv.FormatInt(x.ID, 10), Details: map[string]any{"error": l.EN, "day": x.Day, "scope": x.Scope}})
	e.s.a.invalidateCold()
	log.Printf("[coldtier] decision #%d rejected: %s", x.ID, l.TR)
	return nil
}

// writeQuarantineFiles writes the scope's unlocked rows (digest slices) to the quarantine files and returns the file list. The file key is specific to the decision; retrying at the memory limit
// (chmem.Idempotent) is safe.
func (e *coldExporter) writeQuarantineFiles(ctx context.Context, x ColdLateException, sc exceptionScope) ([]ColdQuarantineFile, error) {
	s := e.s
	cctx := coldCompareCtx(sc.Ctx)
	n, err := s.hotCount(cctx, sc.Cond, sc.Args)
	if err != nil {
		return nil, err
	}
	parts := slicesFor(cctx, n)
	var files []ColdQuarantineFile
	conn := s.a.GM.Repo.Conn
	for p := uint64(0); p < parts; p++ {
		pc := sc.Cond + coldUnlockedCond(sc.Src, parts, p)
		var cnt uint64
		if err := conn.QueryRow(cctx, `SELECT count() FROM `+coldActivityTbl+` WHERE `+pc+coldCompareTail(sc.Src), sc.Args...).Scan(&cnt); err != nil {
			return nil, err
		}
		if cnt == 0 {
			continue
		}
		if err := e.alive(ctx); err != nil {
			return nil, err
		}
		key := quarantineFileKey(x.ID, len(files)+1)
		if err := lateHook("quarantine-file"); err != nil {
			return nil, err
		}
		ins := fmt.Sprintf("INSERT INTO FUNCTION %s SELECT %s FROM %s WHERE %s SETTINGS s3_truncate_on_insert = 1, output_format_parquet_compression_method = 'zstd', output_format_parquet_row_group_size = 100000"+coldLateSettings(true),
			e.s3Func(key, ""), coldExportSelect(e.cols), coldActivityTbl, pc)
		if err := conn.Exec(chmem.Idempotent(cctx), ins, sc.Args...); err != nil {
			return nil, wrapL("karantina dosyası kilitli depoya yazılamadı: ", "the quarantine file could not be written to the locked store: ", err)
		}
		files = append(files, ColdQuarantineFile{Key: key, Rows: int64(cnt), Part: len(files) + 1})
	}
	if len(files) == 0 {
		return nil, errL("karara giren satır kalmadı (sıcak tablodan gitmiş ya da arşive alınmış)", "no rows left for the decision (gone from the hot table or taken into the archive)")
	}
	return files, nil
}

// quarantineDigest is the digest of the quarantine files' (log_id, received_at, content): the total of the files in the file list.
func (e *coldExporter) quarantineDigest(ctx context.Context, files []ColdQuarantineFile) (tupleDigest, error) {
	var total tupleDigest
	for _, f := range files {
		var d tupleDigest
		q := fmt.Sprintf("SELECT count(), sum(h), groupBitXor(h) FROM (SELECT %s AS h FROM %s)", coldTupleHashFor(e.cols), e.s3Func(f.Key, coldStructure(e.cols)))
		if err := e.s.a.GM.Repo.Conn.QueryRow(coldCompareCtx(ctx), q).Scan(&d.N, &d.Sum, &d.Xor); err != nil {
			return total, wrapL("karantina dosyası geri okunamadı ("+f.Key+"): ", "a quarantine file could not be read back ("+f.Key+"): ", err)
		}
		if int64(d.N) != f.Rows {
			return total, mismatchErr(errL(fmt.Sprintf("karantina dosyasında %s satır var, %s bekleniyordu (%s)", nTR(int64(d.N)), nTR(f.Rows), f.Key), fmt.Sprintf("the quarantine file has %s rows, %s expected (%s)", nEN(int64(d.N)), nEN(f.Rows), f.Key)))
		}
		total = total.add(d)
	}
	return total, nil
}

// verifyQuarantineFiles verifies that the files' digest is the same as the one the decision pinned.
func (e *coldExporter) verifyQuarantineFiles(ctx context.Context, files []ColdQuarantineFile, pinned tupleDigest) error {
	got, err := e.quarantineDigest(ctx, files)
	if err != nil {
		return err
	}
	if got != pinned {
		return mismatchErr(errLf("karantina dosyalarının özeti karardan farklı (dosya %s, karar %s): satırlar yazım sırasında değişti; karar geçerli değil",
			"the quarantine files' digest differs from the decision (files %s, decision %s): rows changed while writing; the decision is not valid", got.String(), pinned.String()))
	}
	return nil
}

// quarantineExtent is the received_at range and event days of the quarantine files (verification selects the relevant quarantine by this range).
func (e *coldExporter) quarantineExtent(ctx context.Context, files []ColdQuarantineFile) (time.Time, time.Time, []string, error) {
	var lo, hi time.Time
	var days []string
	for _, f := range files {
		var a, b time.Time
		var ds []string
		q := fmt.Sprintf("SELECT min(received_at), max(received_at), arraySort(groupUniqArray(toString(toYYYYMMDD(sql_timestamp, 'UTC')))) FROM %s", e.s3Func(f.Key, coldStructure(e.cols)))
		if err := e.s.a.GM.Repo.Conn.QueryRow(coldCompareCtx(ctx), q).Scan(&a, &b, &ds); err != nil {
			return lo, hi, nil, err
		}
		if lo.IsZero() || a.Before(lo) {
			lo = a
		}
		if b.After(hi) {
			hi = b
		}
		days = unionDays(days, ds)
	}
	return lo.UTC(), hi.UTC().Add(time.Millisecond), days, nil
}

// ---- supersede: the rows were later taken into the archive ----

// supersedeArchived marks a decision "superseded" if ALL the quarantine rows of the sealed decisions were later taken into the archive (daily + unmerged block files): the record stays, but the
// evidence pack/status do not say "not in the archive" for these rows and the totals are not double counted. At most 10 decisions per verification round.
func (s *ColdTierService) supersedeArchived(ctx context.Context, st *coldtier.Store, cols []coldCol) {
	xs, err := s.lateExceptions(ctx, "state = 'sealed' AND superseded_at IS NULL", nil, 10, false)
	if err != nil {
		return
	}
	for _, x := range xs {
		if len(x.Files) == 0 || len(x.Days) == 0 {
			continue
		}
		// N4: the comparison reads the TOPMOST version of the quarantine files; a file hidden with a delete marker or written over with other content cannot be the proof that "the rows are in the archive".
		// The pinned versions are verified first; if they do not pass the decision is NOT superseded (the record stays, the error is already visible in the day verification and the drop check).
		if err := checkQuarantinePins(ctx, st, x.Files); err != nil {
			log.Printf("[coldtier] decision #%d was not superseded: the quarantine files are not at the pinned version: %v", x.ID, err)
			continue
		}
		patterns := make([]string, 0, len(x.Days))
		for _, d := range x.Days {
			files, err := s.coldDayFiles(ctx, d, d, nil)
			if err != nil {
				patterns = nil
				break
			}
			patterns = append(patterns, files...)
		}
		arch := coldUnionSource(st, patterns, cols)
		if arch == "" {
			continue
		}
		keys := make([]string, len(x.Files))
		for i, f := range x.Files {
			keys[i] = f.Key
		}
		q := coldUnionSource(st, keys, cols)
		var left uint64
		qq := `SELECT count() FROM ` + q + ` WHERE (toUUID(log_id), received_at) NOT IN (SELECT toUUID(log_id), received_at FROM ` + arch + ` WHERE log_id IN (SELECT log_id FROM ` + q + `)) SETTINGS ` + coldParquetLoose
		if err := s.a.GM.Repo.Conn.QueryRow(coldCompareCtx(ctx), qq).Scan(&left); err != nil || left != 0 {
			continue
		}
		note := supersedeNoteTR
		if res, err := s.db().ExecContext(ctx, `UPDATE cold_late_exceptions SET superseded_at = NOW(), superseded_note = $2 WHERE id = $1 AND superseded_at IS NULL`, x.ID, note); err == nil {
			if n, _ := res.RowsAffected(); n == 1 {
				s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_late_quarantine_superseded", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "info",
					TargetType: "cold_late_exception", TargetID: strconv.FormatInt(x.ID, 10), Details: map[string]any{"rows": x.Rows, "note": note, "note_en": supersedeNoteEN}})
			}
		}
	}
}

// ---- before dropping the hot tier: archive or sealed quarantine ----

// hotDropQuarantineCheck re-proves, row by row (identity + content), before dropping that ALL the hot rows are in the archive or in sealed quarantine for the month's days with decisions.
// If the quarantine objects cannot be read (deleted, hidden, store unreachable) it returns an error and the month is not dropped. For days with no decision the day check (hot_mod_at) applies.
func (s *ColdTierService) hotDropQuarantineCheck(ctx context.Context, cfg coldtier.Config, month string, days []string) (bool, string) {
	rows, err := s.db().QueryContext(ctx, `SELECT DISTINCT d FROM cold_late_exceptions x, unnest(x.days) d WHERE x.state = 'sealed' AND x.superseded_at IS NULL AND d = ANY($1) ORDER BY d`, pq.Array(days))
	if err != nil {
		return false, "PostgreSQL okunamadı: " + err.Error()
	}
	var ds []string
	for rows.Next() {
		var d string
		if rows.Scan(&d) == nil {
			ds = append(ds, d)
		}
	}
	rows.Close()
	if len(ds) == 0 {
		return true, ""
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return false, "kilitli depo açılamadı: " + err.Error()
	}
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return false, "ClickHouse okunamadı: " + err.Error()
	}
	for _, d := range ds {
		cond, args, err := s.dayScopeCond(ctx, d)
		if err != nil {
			return false, "ClickHouse okunamadı: " + err.Error()
		}
		if cond, err = s.condWithQuarantine(ctx, st, cond, quarantineFilter{Day: d}); err != nil {
			return false, "karantina okunamadı: " + err.Error()
		}
		files, err := s.coldDayFiles(ctx, d, d, nil)
		if err != nil {
			return false, "PostgreSQL okunamadı: " + err.Error()
		}
		us, err := s.unlockedStats(ctx, cond, args, coldUnionSource(st, files, cols))
		if err != nil {
			return false, "karantina okunamadı: " + err.Error()
		}
		if us.N > 0 {
			return false, fmt.Sprintf("%s gününde %d sıcak satır ne arşivde ne mühürlü karantinada", d, us.N)
		}
	}
	return true, ""
}

// pendingExceptionsBlockMonth is the number of invalid (pending/legacy) decisions affecting the month: if a decision was made but its quarantine is not locked that month is not dropped.
func (s *ColdTierService) pendingExceptionsBlockMonth(ctx context.Context, d0, d1 string, from, to time.Time) int64 {
	var n int64
	_ = s.db().QueryRowContext(ctx, `SELECT count(*) FROM cold_late_exceptions WHERE state IN ('pending', 'legacy') AND
		((scope = 'day' AND trim(day) >= $1 AND trim(day) <= $2) OR (scope = 'block' AND block_start >= $3 AND block_start < $4))`, d0, d1, from, to).Scan(&n)
	return n
}

// ---- return from disaster: catalog ----

// ColdCatalogConflict is the unresolvable situation where the decision manifest in the locked store and the decision with the SAME id in PostgreSQL differ (two sealed decisions with the same id; fourth review M2).
type ColdCatalogConflict struct {
	ExceptionID int64     `json:"exception_id"`
	StoreDigest string    `json:"store_digest"`
	PGDigest    string    `json:"pg_digest"`
	PGState     string    `json:"pg_state"`
	Detail      string    `json:"detail"`
	DetectedAt  time.Time `json:"detected_at"`
}

func (s *ColdTierService) catalogConflicts(ctx context.Context) []ColdCatalogConflict {
	out := []ColdCatalogConflict{}
	if s.db() == nil {
		return out
	}
	rows, err := s.db().QueryContext(ctx, `SELECT exception_id, store_digest, pg_digest, pg_state, detail, detected_at FROM cold_catalog_conflicts WHERE resolved_at IS NULL ORDER BY exception_id LIMIT 50`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var c ColdCatalogConflict
		if rows.Scan(&c.ExceptionID, &c.StoreDigest, &c.PGDigest, &c.PGState, &c.Detail, &c.DetectedAt) == nil {
			c.DetectedAt = c.DetectedAt.UTC()
			out = append(out, c)
		}
	}
	return out
}

// exceptionIDFromKey gives the id in the key "late-exceptions/v1/<id>/...".
func exceptionIDFromKey(key string) (int64, bool) {
	rest := strings.TrimPrefix(key, quarantinePrefix)
	if rest == key {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.SplitN(rest, "/", 2)[0], 10, 64)
	return n, err == nil && n > 0
}

// freshExceptionID reserves a new decision id unused both in PostgreSQL and in the locked store (storeMax) and brings the sequence to it.
func freshExceptionID(ctx context.Context, db *sql.DB, storeMax int64) (int64, error) {
	var id int64
	err := db.QueryRowContext(ctx, `SELECT setval(pg_get_serial_sequence('cold_late_exceptions', 'id'),
		GREATEST(nextval(pg_get_serial_sequence('cold_late_exceptions', 'id')), (SELECT coalesce(max(id), 0) FROM cold_late_exceptions) + 1, $1::bigint + 1))`, storeMax).Scan(&id)
	return id, err
}

// rekeyCollidingPending, if decision #N in the locked store is another decision, moves the pending decision to a new id and brings the decision in the store back from the catalog (M2).
func (e *coldExporter) rekeyCollidingPending(ctx context.Context, x ColdLateException, prev quarantineManifest) error {
	s := e.s
	keys, err := e.st.List(ctx, quarantinePrefix, 0)
	if err != nil {
		return err
	}
	var storeMax int64
	for _, k := range keys {
		if id, ok := exceptionIDFromKey(k); ok && id > storeMax {
			storeMax = id
		}
	}
	newID, err := freshExceptionID(ctx, s.db(), storeMax)
	if err != nil {
		return err
	}
	res, err := s.db().ExecContext(ctx, `UPDATE cold_late_exceptions SET id = $2, last_error = '', last_error_en = '' WHERE id = $1 AND state = 'pending'`, x.ID, newID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	log.Printf("[coldtier] decision #%d: another decision with the same identity exists in the locked store (digest %s): moved to the identity of pending decision #%d", x.ID, prev.Digest, newID)
	s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_late_exception_rekeyed", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "warning",
		TargetType: "cold_late_exception", TargetID: strconv.FormatInt(newID, 10), Details: map[string]any{"old_id": x.ID, "new_id": newID, "store_digest": prev.Digest, "digest": x.Digest}})
	if _, err := s.catchUpQuarantines(ctx, s.db(), e.st, keys); err != nil {
		return err
	}
	s.a.invalidateCold()
	return nil
}

// withdrawSupersededLegacy, when a decision is sealed, marks the quarantine-less (legacy) 089 decision of the same scope as withdrawn: the day/block for which a decision is made again is not
// blocked forever by the legacy record (M2).
func (s *ColdTierService) withdrawSupersededLegacy(ctx context.Context, x ColdLateException) {
	note := fmt.Sprintf("yeniden karar verildi: #%d / re-decided as #%d", x.ID, x.ID)
	var res sql.Result
	var err error
	switch x.Scope {
	case "day":
		res, err = s.db().ExecContext(ctx, `UPDATE cold_late_exceptions SET state = 'withdrawn', withdrawn_at = NOW(), withdrawn_by = 'system', withdrawn_note = $3
			WHERE state = 'legacy' AND scope = 'day' AND trim(day) = $1 AND id <> $2`, x.Day, x.ID, note)
	case "block":
		res, err = s.db().ExecContext(ctx, `UPDATE cold_late_exceptions SET state = 'withdrawn', withdrawn_at = NOW(), withdrawn_by = 'system', withdrawn_note = $4
			WHERE state = 'legacy' AND scope = 'block' AND block_start = $1 AND kind = $2 AND id <> $3`, x.BlockStart, x.Kind, x.ID, note)
	default:
		return
	}
	if err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_late_exception_withdrawn", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "info",
				TargetType: "cold_late_exception", TargetID: strconv.FormatInt(x.ID, 10), Details: map[string]any{"legacy_withdrawn": n, "reason": "re-decided", "day": x.Day, "scope": x.Scope}})
		}
	}
}

var errExceptionNotWithdrawable = errors.New("decision cannot be withdrawn")

// withdrawException withdraws a pending (or invalid: legacy / refused) decision (administrator; a note is mandatory). A sealed decision cannot be withdrawn (locked quarantine cannot be deleted).
func (s *ColdTierService) withdrawException(ctx context.Context, id int64, by, note string) (ColdLateException, error) {
	res, err := s.db().ExecContext(ctx, `UPDATE cold_late_exceptions SET state = 'withdrawn', withdrawn_at = NOW(), withdrawn_by = $2, withdrawn_note = $3, last_error = '', last_error_en = ''
		WHERE id = $1 AND state IN ('pending', 'legacy', 'refused')`, id, by, note)
	if err != nil {
		return ColdLateException{}, err
	}
	xs, lerr := s.lateExceptions(ctx, "id = $1", []any{id}, 1, false)
	if lerr != nil {
		return ColdLateException{}, lerr
	}
	if len(xs) == 0 {
		return ColdLateException{}, sql.ErrNoRows
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return xs[0], errExceptionNotWithdrawable
	}
	// It leaves the month block: let the day/block check be retried immediately.
	switch xs[0].Scope {
	case "day":
		_, _ = s.db().ExecContext(ctx, `UPDATE cold_day_checks SET heal_tried_at = NULL WHERE day = $1`, xs[0].Day)
	case "block":
		_, _ = s.db().ExecContext(ctx, `UPDATE cold_blocks SET heal_tried_at = NULL WHERE block_start = $1 AND kind = $2`, xs[0].BlockStart, xs[0].Kind)
	}
	s.a.invalidateCold()
	return xs[0], nil
}

// pinFileVersions pins the version of the quarantine files (if not yet pinned) as the current topmost version.
func (e *coldExporter) pinFileVersions(ctx context.Context, files []ColdQuarantineFile) error {
	for i := range files {
		if files[i].Version != "" {
			continue
		}
		v, err := e.st.LatestVersion(ctx, files[i].Key)
		if err != nil {
			return wrapL("karantina dosyasının sürümü okunamadı ("+files[i].Key+"): ", "a quarantine file's version could not be read ("+files[i].Key+"): ", err)
		}
		files[i].Version, files[i].ReadVersion = v, v
	}
	return nil
}

// errQuarantineMismatch: the content of the quarantine file is not the same as the set the decision pinned (NOT a read error).
var errQuarantineMismatch = errors.New("quarantine content mismatch")

func mismatchErr(err error) error {
	l := locOfErr(err)
	return &locErr{tr: l.TR, en: l.EN, cause: errQuarantineMismatch}
}

const (
	supersedeNoteTR = "karantinadaki satırların hepsi sonradan arşive alındı"
	supersedeNoteEN = "all quarantined rows were later taken into the archive"
)

// catchUpQuarantines writes back, with their OWN ids, the decisions from the locked store's decision manifests that are not in PostgreSQL; if the quarantine files exist in the store the decision returns as 'sealed' (the locked
// objects are already locked). keys: the objects under the late-exceptions/ prefix. If a decision with the same id EXISTS in PostgreSQL and its digest differs (the id was reused after a return from an old backup) this is NOT
// SILENTLY skipped: if the decision in PostgreSQL is not sealed it is moved to a new id and the decision in the store is written back; if both are sealed the conflict is recorded (status + alarm).
func (s *ColdTierService) catchUpQuarantines(ctx context.Context, db *sql.DB, st *coldtier.Store, keys []string) (int, error) {
	type hv struct{ digest, state string }
	have := map[int64]hv{}
	rows, err := db.QueryContext(ctx, `SELECT id, digest, state FROM cold_late_exceptions`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id int64
		var h hv
		if rows.Scan(&id, &h.digest, &h.state) == nil {
			have[id] = h
		}
	}
	rows.Close()
	var storeMax int64
	for _, k := range keys {
		if id, ok := exceptionIDFromKey(k); ok && id > storeMax {
			storeMax = id
		}
	}
	added := 0
	for _, key := range keys {
		if !strings.HasPrefix(key, quarantinePrefix) || !strings.HasSuffix(key, "/manifest.json") {
			continue
		}
		var m quarantineManifest
		if found, err := st.GetJSON(ctx, key, &m); err != nil || !found || m.Kind != "quarantine" || m.ID <= 0 || quarantineManifestKey(m.ID) != key {
			log.Printf("[coldtier] catalog: could not read the decision manifest or it is inconsistent (%s): %v", key, err)
			continue
		}
		if h, ok := have[m.ID]; ok {
			if h.digest == m.Digest {
				continue
			}
			if h.state == exStateSealed {
				s.recordCatalogConflict(ctx, db, m.ID, m.Digest, h.digest, h.state, "two sealed decisions share one id: the locked store's record and the PostgreSQL record are different row sets")
				continue
			}
			newID, err := freshExceptionID(ctx, db, storeMax)
			if err != nil {
				return added, err
			}
			storeMax = newID
			if _, err := db.ExecContext(ctx, `UPDATE cold_late_exceptions SET id = $2 WHERE id = $1`, m.ID, newID); err != nil {
				return added, err
			}
			have[newID] = h
			delete(have, m.ID)
			log.Printf("[coldtier] catalog: decision #%d (%s) in PostgreSQL differs from the decision with the same identity in the store: moved to identity #%d, the decision in the store is being written back", m.ID, h.state, newID)
			s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_late_exception_rekeyed", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "warning",
				TargetType: "cold_late_exception", TargetID: strconv.FormatInt(newID, 10), Details: map[string]any{"old_id": m.ID, "new_id": newID, "store_digest": m.Digest, "digest": h.digest, "state": h.state}})
		}
		state := exStateSealed
		for _, f := range m.Files {
			if ok, err := st.Exists(ctx, f.Key); err != nil || !ok {
				state = exStatePending // no quarantine file: the decision is not counted valid
			}
		}
		scope := m.Scope
		if scope == "" {
			scope = "day"
		}
		scopeKey := "day|" + m.Day
		var bs any
		if scope == "block" {
			scopeKey, bs = "block|"+m.BlockKind+"|"+m.BlockStart.UTC().Format(time.RFC3339), m.BlockStart.UTC()
		}
		viol := []byte("{}")
		if m.Violation != nil {
			viol, _ = json.Marshal(m.Violation)
		}
		for i := range m.Files { // pinned versions come from the manifest; otherwise the current version
			if m.Files[i].Version == "" {
				if v, err := st.LatestVersion(ctx, m.Files[i].Key); err == nil {
					m.Files[i].Version, m.Files[i].ReadVersion = v, v
				}
			} else if m.Files[i].ReadVersion == "" {
				m.Files[i].ReadVersion = m.Files[i].Version
			}
		}
		fj, _ := json.Marshal(m.Files)
		mver, _ := st.LatestVersion(ctx, key)
		res, err := db.ExecContext(ctx, `INSERT INTO cold_late_exceptions (id, scope, day, block_start, kind, scope_key, rows, digest, decided_by, decided_at, note, violation, object_key, manifest_key, state, days, recv_min, recv_max, files, sealed_at, manifest_version, manifest_read_version)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13, $13, $14, $15, $16, $17, $18::jsonb, $19, $20, $20) ON CONFLICT DO NOTHING`,
			m.ID, scope, m.Day, bs, m.BlockKind, scopeKey, m.Rows, m.Digest, m.DecidedBy, m.DecidedAt, m.Note, string(viol), key, state, pq.Array(m.Days), m.RecvMin, m.RecvMax, string(fj), m.SealedAt, mver)
		if err != nil {
			return added, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			added++
			have[m.ID] = hv{m.Digest, state}
			_, _ = db.ExecContext(ctx, `UPDATE cold_catalog_conflicts SET resolved_at = NOW() WHERE exception_id = $1 AND resolved_at IS NULL`, m.ID)
		}
	}
	if added > 0 {
		_, _ = db.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence('cold_late_exceptions', 'id'), (SELECT max(id) FROM cold_late_exceptions))`)
	}
	return added, nil
}

// recordCatalogConflict records an unresolvable catalog conflict (a single row per id; visible in the status and the alarm).
func (s *ColdTierService) recordCatalogConflict(ctx context.Context, db *sql.DB, id int64, storeDigest, pgDigest, pgState, detail string) {
	res, err := db.ExecContext(ctx, `INSERT INTO cold_catalog_conflicts (exception_id, store_digest, pg_digest, pg_state, detail) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (exception_id) DO UPDATE SET store_digest = EXCLUDED.store_digest, pg_digest = EXCLUDED.pg_digest, pg_state = EXCLUDED.pg_state, detail = EXCLUDED.detail, resolved_at = NULL
		WHERE cold_catalog_conflicts.resolved_at IS NOT NULL OR cold_catalog_conflicts.store_digest <> EXCLUDED.store_digest OR cold_catalog_conflicts.pg_digest <> EXCLUDED.pg_digest`, id, storeDigest, pgDigest, pgState, detail)
	if err != nil {
		log.Printf("[coldtier] could not save the catalog conflict (#%d): %v", id, err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("[coldtier] catalog CONFLICT: decision #%d exists both in the locked store and in PostgreSQL and the row sets differ (store %s, PostgreSQL %s): needs an administrator's review", id, storeDigest, pgDigest)
		s.a.auditEnqueue(AuditEvent{Category: AuditCatIntegrity, Action: "cold_catalog_conflict", Actor: "system", ActorRole: "system", AuthMethod: "system", Severity: "critical",
			TargetType: "cold_late_exception", TargetID: strconv.FormatInt(id, 10), Details: map[string]any{"store_digest": storeDigest, "pg_digest": pgDigest, "pg_state": pgState}})
	}
}

// errNoQuarantine: no decision was found for the download or its quarantine is not locked.
var errNoQuarantine = errors.New("quarantine not available")

// pendingExceptionCount is the number of the day's pending decisions (whose quarantine is not yet locked).
func (s *ColdTierService) pendingExceptionCount(ctx context.Context, day string) int64 {
	var n int64
	_ = s.db().QueryRowContext(ctx, `SELECT count(*) FROM cold_late_exceptions WHERE state = 'pending' AND scope = 'day' AND trim(day) = $1`, day).Scan(&n)
	return n
}

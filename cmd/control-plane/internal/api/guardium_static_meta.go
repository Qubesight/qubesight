// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Guardium static tables and the month-start rule (2.0.101; docs/testing/2.0.101/guardium-archive-month-start.md).
//
// Guardium archives the static tables (GDM_ACCESS, GDM_CONSTRUCT, GDM_SENTENCE, GDM_OBJECT, GDM_FIELD) in FULL on the 1st of the month and only with
// new/changed rows on the other days (IBM: to restore one day, either all days from the 1st of the month to that day, or that day + the 1st of the next month).
// Restore derivation used to resolve the object/verb from that day's file and the cumulative mapping tables (guardium_object_join / sentence) and write it to the
// row (meta_resolved = 1). When the month-start file arrived later or the day's file did not carry the object, the row stayed
// "resolved" with an empty object, and the query side (meta_resolved = 1) never looked at the cumulative mapping. This file does three things:
//
//  1. Month-start companions: a manually started restore adds, for the selected mid-month days, the not-yet-restored files of the 1st of that month and of the
//     1st of the next month (same environment + device) to the queue (monthStartCompanions). A scheduled restore already takes files in date order.
//  2. Full SQL -> Guardium construct mapping without an execution (GDM_CONSTRUCT_INSTANCE): Guardium's ORIGINAL_SQL turns literals into "?".
//     Both sides are normalized with the same rule (guardiumSQLKey; Go and ClickHouse RE2 use the same expressions); if the key resolves to a SINGLE construct
//     on the device, construct_id is written, and the object/verb come from Guardium's own tables (field_origin "sqlmatch:construct_id").
//  3. Re-resolution (reresolveRestoreMetadata): maps the restore DB_SQL rows with an empty construct ID and brings those whose
//     object/verb differ in the cumulative mapping to the latest Guardium value; with a rewrite that preserves all columns (log_id/sql_timestamp the same).
//     When a restore job finishes it runs on its own for the months processed (+/- 1 month); POST /api/v1/guardium/restore/reresolve runs it manually (including dry run).
//
// The query side also: even if meta_resolved = 1, if the stored object/verb is EMPTY it falls back to the cumulative mapping (enableResolvedMetadataExpressions).

// The guardiumSQLKey rules. The order matters; the ClickHouse expression (guardiumSQLKeyExpr) applies the same order.
var (
	sqlKeyStringLit = `'(?:[^']|'')*'`          // single-quoted text literal (including the '' escape)
	sqlKeyNumberLit = `\b[0-9]+(?:\.[0-9]+)?\b` // numeric literal (not inside identifiers such as t1)
	sqlKeySpace     = `\s+`                     // every run of whitespace becomes a single space
	sqlKeyTrailing  = `;\s*$`                   // sondaki ;
	reSQLKeyString  = regexp.MustCompile(sqlKeyStringLit)
	reSQLKeyNumber  = regexp.MustCompile(sqlKeyNumberLit)
	reSQLKeySpace   = regexp.MustCompile(sqlKeySpace)
	reSQLKeyTrail   = regexp.MustCompile(sqlKeyTrailing)
)

// guardiumSQLKey produces the mapping key from Full SQL or GDM_CONSTRUCT.ORIGINAL_SQL: text and number literals become "?", whitespace is single,
// the trailing ";" is dropped, ASCII upper case. The literals that Guardium turns into "?" and the literals of the raw SQL come down to the same key.
func guardiumSQLKey(s string) string {
	s = reSQLKeyString.ReplaceAllString(s, "?")
	s = reSQLKeyNumber.ReplaceAllString(s, "?")
	s = reSQLKeySpace.ReplaceAllString(s, " ")
	s = reSQLKeyTrail.ReplaceAllString(s, "")
	return asciiUpper(strings.TrimSpace(s))
}

// asciiUpper upper-cases only a-z: the same as ClickHouse upper() (for letters like Turkish i/dotless i, Unicode upper-casing differed on the two sides).
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

// guardiumSQLKeyExpr is the ClickHouse counterpart of guardiumSQLKey (same RE2 expressions, same order, only ASCII upper-casing).
func guardiumSQLKeyExpr(col string) string {
	e := fmt.Sprintf("replaceRegexpAll(%s, %s, '?')", col, chQuote(sqlKeyStringLit))
	e = fmt.Sprintf("replaceRegexpAll(%s, %s, '?')", e, chQuote(sqlKeyNumberLit))
	e = fmt.Sprintf("replaceRegexpAll(%s, %s, ' ')", e, chQuote(sqlKeySpace))
	e = fmt.Sprintf("replaceRegexpAll(%s, %s, '')", e, chQuote(sqlKeyTrailing))
	return "upper(trimBoth(" + e + "))"
}

// constructKeyIndexSQL gives the key -> construct_id mapping from a device's constructs in the mirror; a key that resolves to more than one construct
// (risk of a wrong mapping) is left out.
func constructKeyIndexSQL() string {
	return fmt.Sprintf(`SELECT k, any(cid0) AS cid FROM (
	SELECT %s AS k, CONSTRUCT_ID AS cid0
	FROM ga_gdm_construct
	WHERE %s = ? AND notEmpty(ifNull(ORIGINAL_SQL, '')) AND notEmpty(CONSTRUCT_ID)
) WHERE notEmpty(k) GROUP BY k HAVING uniqExact(cid0) = 1`, guardiumSQLKeyExpr("ifNull(ORIGINAL_SQL, '')"), accessDeviceExpr)
}

// loadConstructKeyIndex loads the device's construct key mapping (empty if there is no mirror). Called once per restore file; the mirror
// also contains that file's constructs (the mirror is written before the stream).
func (gm *GuardiumManager) loadConstructKeyIndex(ctx context.Context, device string) map[string]string {
	out := map[string]string{}
	if device == "" || !gm.mirrorTableExists(ctx, "ga_gdm_construct") {
		return out
	}
	rows, err := gm.Repo.Conn.Query(ctx, constructKeyIndexSQL(), device)
	if err != nil {
		log.Printf("[restore-static] %s: could not read the construct mapping (only the construct from the execution will be used): %v", device, err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k, cid string
		if rows.Scan(&k, &cid) == nil && k != "" && cid != "" {
			out[k] = cid
		}
	}
	return out
}

// matchConstructBySQL finds the construct ID from the key mapping for a Full SQL without an execution.
func matchConstructBySQL(index map[string]string, fullSQL string) string {
	if len(index) == 0 || strings.TrimSpace(fullSQL) == "" {
		return ""
	}
	return index[guardiumSQLKey(fullSQL)]
}

// ---- 1. Month-start companions ----

type restoreFileState struct {
	file   GuardiumRestoreFile
	status string
}

func firstOfMonth(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// monthStartCompanions returns, for the selected mid-month files, the files of the 1st of that month and of the 1st of the next month (same environment, same device) that are not yet
// restored (not done) and not in the selection. If the 1st of the month is selected, no companion is looked up for that month.
func monthStartCompanions(selected []GuardiumRestoreFile, known map[string]restoreFileState) []GuardiumRestoreFile {
	inSel := map[string]bool{}
	for _, f := range selected {
		inSel[f.FileName] = true
	}
	// (device, day) -> files
	byDay := map[string][]restoreFileState{}
	for _, s := range known {
		k := s.file.Device + "|" + s.file.DataDate.UTC().Format("2006-01-02")
		byDay[k] = append(byDay[k], s)
	}
	want := map[string]bool{}
	var out []GuardiumRestoreFile
	add := func(device string, day time.Time) {
		for _, s := range byDay[device+"|"+day.Format("2006-01-02")] {
			if inSel[s.file.FileName] || want[s.file.FileName] || s.status == "done" || s.status == "restoring" {
				continue
			}
			want[s.file.FileName] = true
			out = append(out, s.file)
		}
	}
	for _, f := range selected {
		d := f.DataDate.UTC()
		if d.IsZero() || f.Device == "" || d.Day() == 1 {
			continue
		}
		add(f.Device, firstOfMonth(d))
		add(f.Device, firstOfMonth(d).AddDate(0, 1, 0))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].DataDate.Equal(out[j].DataDate) {
			return out[i].DataDate.Before(out[j].DataDate)
		}
		return out[i].FileName < out[j].FileName
	})
	return out
}

// ---- 3. Re-resolution ----

// reresolveCandidatesSQL returns, from the device's restore DB_SQL rows, those whose construct can be mapped or whose object/verb differ from the cumulative mapping,
// and the new values. The latest version of the row is used. whereExtra narrows the scope (e.g. a sql_timestamp range).
func reresolveCandidatesSQL(whereExtra string) string {
	w := "source = ? AND request_type = 'DB_SQL' AND sql_query != ''"
	if whereExtra != "" {
		w += " AND " + whereExtra
	}
	return fmt.Sprintf(`SELECT log_id, sql_timestamp, construct_id, objects, object_type, toString(verb), affected_tables, toString(field_origin),
	new_cid, matched, j_names, j_types, j_tables, j_verb
FROM (
	SELECT g.log_id AS log_id, g.sql_timestamp AS sql_timestamp, g.construct_id AS construct_id, g.objects AS objects,
		g.object_type AS object_type, g.verb AS verb, g.affected_tables AS affected_tables, g.field_origin AS field_origin,
		if(g.construct_id != '', g.construct_id, ifNull(m.cid, '')) AS new_cid, g.construct_id = '' AND ifNull(m.cid, '') != '' AS matched,
		joinGet('guardium_object_join', 'object_names', ?, new_cid) AS j_names,
		joinGet('guardium_object_join', 'object_types', ?, new_cid) AS j_types,
		joinGet('guardium_object_join', 'table_names', ?, new_cid) AS j_tables,
		joinGet('guardium_sentence_global_join', 'verb', new_cid) AS j_verb
	FROM (
		SELECT log_id, sql_timestamp, construct_id, objects, object_type, verb, affected_tables, field_origin, %s AS k
		FROM global_db_activity_logs FINAL
		WHERE %s
	) AS g
	LEFT JOIN (%s) AS m ON m.k = g.k
)
WHERE new_cid != '' AND (matched
	OR (notEmpty(j_names) AND objects != arrayStringConcat(j_names, ', '))
	OR (j_verb != '' AND toString(verb) != j_verb))
SETTINGS do_not_merge_across_partitions_select_final = 1, join_use_nulls = 1`,
		guardiumSQLKeyExpr("sql_query"), w, constructKeyIndexSQL())
}

type reresolveStats struct {
	Device   string `json:"device"`
	Rows     int    `json:"rows"`
	Matched  int    `json:"matched_construct"`
	Objects  int    `json:"objects_changed"`
	Verbs    int    `json:"verbs_changed"`
	Capped   bool   `json:"capped"`
	DryRun   bool   `json:"dry_run"`
	Duration string `json:"duration"`
}

// reresolveRestoreMetadata re-resolves a device's restore DB_SQL rows (see the file header, item 3). limit is an upper bound (0 = 200,000);
// a dry run only counts.
func (gm *GuardiumManager) reresolveRestoreMetadata(ctx context.Context, device, whereExtra string, dryRun bool, limit int) (reresolveStats, error) {
	st := reresolveStats{Device: device, DryRun: dryRun}
	t0 := time.Now()
	defer func() { st.Duration = time.Since(t0).Round(time.Millisecond).String() }()
	if device == "" || !resolvedMetadataColumns.Load() || !fidelityColumnsReady.Load() {
		return st, nil
	}
	if limit <= 0 {
		limit = 200000
	}
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		return st, err
	}
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		return st, err
	}
	if !gm.mirrorTableExists(ctx, "ga_gdm_construct") {
		// If there is no mirror, the mapping is only for the existing constructs (the mapping table is an empty subquery): skip so a fake table is not needed.
		return st, nil
	}
	rows, err := gm.Repo.Conn.Query(ctx, reresolveCandidatesSQL(whereExtra), device, device, device, "restore:"+device, device)
	if err != nil {
		return st, fmt.Errorf("yeniden çözümleme adayları: %w", err)
	}
	var patches []rowPatch
	for rows.Next() {
		var logID, cid, objects, objTypes, verb, origin, newCID, jVerb string
		var ts time.Time
		var tables, jNames, jTypes, jTables []string
		var matched bool
		if err := rows.Scan(&logID, &ts, &cid, &objects, &objTypes, &verb, &tables, &origin, &newCID, &matched, &jNames, &jTypes, &jTables, &jVerb); err != nil {
			rows.Close()
			return st, err
		}
		p := rowPatch{LogID: logID, SQLTimestamp: ts, Fields: map[string]string{}}
		if matched {
			p.Fields["construct_id"] = newCID
			p.Fields["field_origin"] = mergeFieldOrigin(origin, "sqlmatch", []string{"construct_id"})
			st.Matched++
		}
		if len(jNames) > 0 {
			if n := strings.Join(jNames, ", "); n != objects {
				p.Fields["objects"] = n
				p.Fields["object_type"] = strings.Join(jTypes, ", ")
				p.Fields["affected_tables"] = encodePatchArray(jTables)
				st.Objects++
			}
		}
		if jVerb != "" && jVerb != verb {
			p.Fields["verb"] = jVerb
			st.Verbs++
		}
		if len(p.Fields) > 0 {
			patches = append(patches, p)
		}
		if len(patches) >= limit {
			st.Capped = true
			break
		}
	}
	rows.Close()
	st.Rows = len(patches)
	if dryRun || len(patches) == 0 {
		return st, nil
	}
	for start := 0; start < len(patches); start += 20000 {
		end := start + 20000
		if end > len(patches) {
			end = len(patches)
		}
		if _, err := gm.rewriteRowsWithPatches(ctx, patches[start:end], false); err != nil {
			return st, fmt.Errorf("yeniden çözümleme yazımı: %w", err)
		}
	}
	return st, nil
}

// reresolveAfterRestoreJob re-resolves, for the devices of a finished restore job, the months processed (+/- 1 month; a month-start file also
// completes the rows of the previous month). An error does not break the job, it is only logged.
func (gm *GuardiumManager) reresolveAfterRestoreJob(ctx context.Context, files []GuardiumRestoreFile) {
	type span struct{ from, to time.Time }
	spans := map[string]*span{}
	for _, f := range files {
		if f.Device == "" || f.DataDate.IsZero() {
			continue
		}
		from := firstOfMonth(f.DataDate.UTC()).AddDate(0, -1, 0)
		to := firstOfMonth(f.DataDate.UTC()).AddDate(0, 2, 0)
		s := spans[f.Device]
		if s == nil {
			spans[f.Device] = &span{from, to}
			continue
		}
		if from.Before(s.from) {
			s.from = from
		}
		if to.After(s.to) {
			s.to = to
		}
	}
	for dev, s := range spans {
		where := fmt.Sprintf("sql_timestamp >= toDateTime64('%s', 3) AND sql_timestamp < toDateTime64('%s', 3)", s.from.Format("2006-01-02 15:04:05"), s.to.Format("2006-01-02 15:04:05"))
		st, err := gm.reresolveRestoreMetadata(ctx, dev, where, false, 0)
		if err != nil {
			log.Printf("[restore-static] %s: re-resolution: %v", dev, err)
			continue
		}
		if st.Rows > 0 {
			log.Printf("[restore-static] %s: %d rows re-resolved (construct mapping %d, object %d, verb %d, at the boundary=%v) - %s",
				dev, st.Rows, st.Matched, st.Objects, st.Verbs, st.Capped, st.Duration)
		}
	}
}

// encodePatchArray / patchArrayColumns: the patch of array columns is carried as text (separated by \x1f).
const patchArraySep = "\x1f"

func encodePatchArray(v []string) string { return strings.Join(v, patchArraySep) }

// ---- API ----

// POST /api/v1/guardium/restore/reresolve {device?, from?, to?, dry_run?}: re-resolves the construct/object/verb of restore rows from the cumulative Guardium
// mappings (admin only; audit record). If device is empty, all restore devices.
func (a *Assurance) handleGuardiumRestoreReresolve(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	var in struct {
		Device string `json:"device"`
		From   string `json:"from"`
		To     string `json:"to"`
		DryRun bool   `json:"dry_run"`
		Limit  int    `json:"limit"`
	}
	if err := decodeJSONOptional(r, &in); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("Geçersiz istek: ", "Invalid request: ", err))
		return
	}
	var where []string
	for _, b := range []struct {
		v, op string
	}{{in.From, ">="}, {in.To, "<"}} {
		if b.v == "" {
			continue
		}
		t, err := time.Parse("2006-01-02", b.v)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("from/to YYYY-AA-GG olmalı", "from/to must be YYYY-MM-DD"))
			return
		}
		where = append(where, fmt.Sprintf("sql_timestamp %s toDateTime64('%s 00:00:00', 3)", b.op, t.Format("2006-01-02")))
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()
	devices := []string{}
	if in.Device != "" {
		devices = append(devices, in.Device)
	} else {
		rows, err := a.GM.Repo.Conn.Query(ctx, "SELECT DISTINCT device FROM guardium_restore_files FINAL WHERE status = 'done' AND device != '' ORDER BY device")
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Cihazlar okunamadı: ", "Devices could not be read: ", err))
			return
		}
		for rows.Next() {
			var d string
			if rows.Scan(&d) == nil {
				devices = append(devices, d)
			}
		}
		rows.Close()
	}
	results := make([]reresolveStats, 0, len(devices))
	for _, d := range devices {
		st, err := a.GM.reresolveRestoreMetadata(ctx, d, strings.Join(where, " AND "), in.DryRun, in.Limit)
		if err != nil {
			a.auditReq(r, "guardium", "restore_reresolve", "failure", "guardium_restore", d, map[string]any{"error": trimText(err.Error(), 200)})
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Yeniden çözümleme: ", "Re-resolve: ", err))
			return
		}
		results = append(results, st)
	}
	if in.DryRun {
		// A dry run only counts what would change: no record (the real run below writes one).
		auth.SuppressRequestAudit(r)
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
		return
	}
	InvalidateReportExecCache()
	a.auditReq(r, "guardium", "restore_reresolve", "success", "guardium_restore", in.Device, map[string]any{"dry_run": false, "from": in.From, "to": in.To, "results": results})
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

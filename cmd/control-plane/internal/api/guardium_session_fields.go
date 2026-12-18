// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
)

// Guardium session fields (2.0.101).
//
// 2026-11-17 lab (.135 collector1): Guardium's daily archive procedure (TURBINE.AGG_EXPORT) exports GDM_SESSION and GDM_CONSTRUCT_INSTANCE
// with 0 rows every day (AGG_TABLES believes they are partitioned, the physical table is not; ARCHIVE_CONDITION contradicts the day range).
// As a result, in Full SQL / error rows coming from the archive, Server Type, Service Name, OS User, Source Program, Client Host, DB Name and
// Session Start/End stayed empty. This file does three things:
//
//  1. login_succeeded: the "Login Succeeded" report now shows the session's own login result (it used to be the SQL's succeeded column).
//  2. Derivation from the access record (interim solution): for a row without a session record, if the client IP + server IP + DB user resolve to a SINGLE value
//     for a field in the same device's GDM_ACCESS mirror, only that field is filled; if the values diverge, that field stays empty
//     (no guessing). The filled fields are written to field_origin as "access:<fields>" and the report shows a "derived" badge.
//  3. The rewrite preserves all columns (rewriteRowsWithPatches): the latest version of the row is written with SELECT g.* REPLACE(...); only the
//     given fields change, log_id/sql_timestamp stay the same, received_at is refreshed (dashboard rule 04898570 does not double count).

// loginSucceededExpr is the "Login Succeeded" expression of the reports. If the column does not exist (old schema) the old behaviour continues.
// In old rows login_succeeded is empty: the succeeded of the session row (SESSION_CONNECT) is already the login result; it stays empty on a SQL row
// (the success of the SQL is not the login result).
func loginSucceededExpr() string {
	if !fidelityColumnsReady.Load() {
		return "succeeded"
	}
	return "if(login_succeeded != '', toString(login_succeeded), if(request_type = 'SESSION_CONNECT', toString(succeeded), ''))"
}

// loginFlagText converts the raw GDM_SESSION.LOGIN_SUCCEEDED value (0/1) to the report's TRUE/FALSE text (same as boolStr).
func loginFlagText(raw string) string {
	switch strings.TrimSpace(raw) {
	case "":
		return ""
	case "0":
		return "FALSE"
	case "TRUE", "FALSE":
		return strings.TrimSpace(raw)
	default:
		return "TRUE"
	}
}

// ---- 3. Rewrite that preserves all columns ----

// rowPatch holds the fields to change in a row. If a field is absent, the value in the row is preserved.
type rowPatch struct {
	LogID        string
	SQLTimestamp time.Time
	Fields       map[string]string
}

// patchableColumns are the text columns rewriteRowsWithPatches may change (allow-list: they enter the SQL as column names).
var patchableColumns = map[string]bool{
	"client_ip": true, "server_ip": true, "sender_ip": true, "client_port": true, "server_port": true, "server_type": true,
	"session_end": true, "session_ignored": true, "db_user": true, "db_name": true, "service_name": true, "source_program": true,
	"os_user": true, "client_hostname": true, "uid_chain": true, "session_start": true, "session_start_mills": true,
	"process_id": true, "compressed_uid_chain": true, "db_protocol": true, "db_protocol_version": true, "network_protocol": true,
	"server_hostname": true, "client_mac": true, "analyzed_client_ip": true, "app_user_name": true, "signature_hash": true,
	"login_succeeded": true, "field_origin": true,
	// Re-resolution of Guardium static tables (guardium_static_meta.go).
	"objects": true, "object_type": true, "verb": true, "construct_id": true,
}

// arrayPatchColumns are the array columns: the patch value is carried as text with the patchArraySep separator ("" = empty array).
var arrayPatchColumns = map[string]bool{"affected_tables": true}

// rewriteRowsWithPatches copies the given rows from their latest versions and rewrites them, changing only the fields in the patch.
// All other columns of the row (affected_tables, error, rule_id, severity, query_category, risk_score ... and any added in future) are preserved:
// previously the backfill listed the columns one by one, and those not in the list (e.g. affected_tables) reverted to the default on rewrite.
// The patch rows go to the query as an external table; no temporary table is created.
//
// onlyEmpty: the value in the patch is written only if the field in the row is empty (except field_origin); derivation never overwrites a filled field.
func (gm *GuardiumManager) rewriteRowsWithPatches(ctx context.Context, patches []rowPatch, onlyEmpty bool) (int, error) {
	if len(patches) == 0 {
		return 0, nil
	}
	colSet := map[string]bool{}
	for _, p := range patches {
		for c := range p.Fields {
			if !patchableColumns[c] && !arrayPatchColumns[c] {
				return 0, fmt.Errorf("yamalanamaz sütun: %s", c)
			}
			colSet[c] = true
		}
	}
	cols := make([]string, 0, len(colSet))
	for c := range colSet {
		cols = append(cols, c)
	}
	sort.Strings(cols)
	defs := []func(*ext.Table) error{ext.Column("log_id", "UUID"), ext.Column("sql_timestamp", "DateTime64(3)")}
	for _, c := range cols {
		defs = append(defs, ext.Column("p_"+c, "Nullable(String)"))
	}
	tbl, err := ext.NewTable("qs_patch", defs...)
	if err != nil {
		return 0, err
	}
	minTs, maxTs := patches[0].SQLTimestamp, patches[0].SQLTimestamp
	for _, p := range patches {
		row := []any{p.LogID, p.SQLTimestamp}
		for _, c := range cols {
			if v, ok := p.Fields[c]; ok {
				vv := v
				row = append(row, &vv)
			} else {
				row = append(row, (*string)(nil))
			}
		}
		if err := tbl.Append(row...); err != nil {
			return 0, fmt.Errorf("yama satırı: %w", err)
		}
		if p.SQLTimestamp.Before(minTs) {
			minTs = p.SQLTimestamp
		}
		if p.SQLTimestamp.After(maxTs) {
			maxTs = p.SQLTimestamp
		}
	}
	repl := []string{"now64(3) AS received_at"}
	for _, c := range cols {
		if arrayPatchColumns[c] {
			// An array cannot be Nullable: the patch value is unwrapped with ifNull, and NULL (field absent from the patch) is distinguished with isNull.
			arr := fmt.Sprintf("if(ifNull(p.p_%[1]s, '') = '', CAST([] AS Array(String)), splitByString(%[2]s, ifNull(p.p_%[1]s, '')))", c, chQuote(patchArraySep))
			if onlyEmpty {
				repl = append(repl, fmt.Sprintf("if(empty(g.%[1]s) AND NOT isNull(p.p_%[1]s), %[2]s, g.%[1]s) AS %[1]s", c, arr))
			} else {
				repl = append(repl, fmt.Sprintf("if(isNull(p.p_%[1]s), g.%[1]s, %[2]s) AS %[1]s", c, arr))
			}
			continue
		}
		if onlyEmpty && c != "field_origin" {
			repl = append(repl, fmt.Sprintf("if(toString(g.%[1]s) = '', ifNull(p.p_%[1]s, ''), toString(g.%[1]s)) AS %[1]s", c))
		} else {
			repl = append(repl, fmt.Sprintf("ifNull(p.p_%[1]s, toString(g.%[1]s)) AS %[1]s", c))
		}
	}
	q := fmt.Sprintf(`INSERT INTO global_db_activity_logs
SELECT g.* REPLACE (%s)
FROM (
	SELECT * FROM global_db_activity_logs
	WHERE sql_timestamp >= ? AND sql_timestamp <= ? AND (sql_timestamp, log_id) IN (SELECT sql_timestamp, log_id FROM qs_patch)
	ORDER BY received_at DESC LIMIT 1 BY log_id
) AS g
INNER JOIN qs_patch AS p ON p.log_id = g.log_id`, strings.Join(repl, ", "))
	qctx := clickhouse.Context(ctx, clickhouse.WithExternalTable(tbl))
	if err := gm.Repo.Conn.Exec(qctx, q, minTs, maxTs); err != nil {
		return 0, err
	}
	return len(patches), nil
}

// ---- 2. Derivation from the access record ----

// accessFillFields are the report columns that can be filled from the access record (GDM_ACCESS) and their counterparts in the mirror.
var accessFillFields = []struct{ col, src string }{
	{"server_type", "SERVER_TYPE"},
	{"service_name", "SERVICE_NAME"},
	{"os_user", "OS_USER"},
	{"source_program", "SOURCE_PROGRAM"},
	{"client_hostname", "CLIENT_HOSTNAME"},
	{"server_hostname", "SERVER_HOSTNAME"},
}

// accessDeviceExpr extracts the device name from the archive file of the mirror row ("739505-collector1.corp.example-w20261117.050002-d....enc").
const accessDeviceExpr = `regexpExtract(_archive_file, '^[0-9]+-(.+?)-w[0-9]{8}', 1)`

// accessFactsSQL gives the single value of each field per (device, client IP, server IP, DB user); if there is more than one value, ".
func accessFactsSQL() string {
	sel := []string{accessDeviceExpr + " AS dev", "CLIENT_IP AS cip", "SERVER_IP AS sip", "upper(DB_USER) AS du"}
	for _, f := range accessFillFields {
		v := fmt.Sprintf("ifNull(nullIf(nullIf(%s, '%s'), ''), '')", f.src, guardiumNull)
		sel = append(sel, fmt.Sprintf("if(uniqExactIf(%[1]s, %[1]s != '') = 1, anyIf(%[1]s, %[1]s != ''), '') AS a_%[2]s", v, f.col))
	}
	return "SELECT " + strings.Join(sel, ", ") + `
	FROM (SELECT * FROM ga_gdm_access ORDER BY _version DESC LIMIT 1 BY ACCESS_ID)
	WHERE CLIENT_IP != '' AND SERVER_IP != ''
	GROUP BY dev, cip, sip, du`
}

// accessFillCandidatesSQL returns the restore rows for which at least one field can be filled from the access record, and their new values.
// Scope: DB_SQL / EXCEPTION / POLICY_VIOLATION rows that come from the archive (restore:) and have an empty session start (no session record);
// the latest version of the row. whereExtra is an additional condition (e.g. a date range).
func accessFillCandidatesSQL(whereExtra string) string {
	sel := []string{"g.log_id", "g.sql_timestamp", "g.field_origin"}
	cond := []string{}
	for _, f := range accessFillFields {
		sel = append(sel, "g."+f.col, "a.a_"+f.col)
		cond = append(cond, fmt.Sprintf("(g.%[1]s = '' AND a.a_%[1]s != '')", f.col))
	}
	w := "startsWith(source, 'restore:') AND request_type IN ('DB_SQL', 'EXCEPTION', 'POLICY_VIOLATION') AND session_start = '' AND client_ip != '' AND server_ip != ''"
	if whereExtra != "" {
		w += " AND " + whereExtra
	}
	// FINAL: the condition applies to the latest version of the row (so an old, incomplete version that has not merged is not a candidate).
	return fmt.Sprintf(`SELECT %s
FROM (
	SELECT log_id, sql_timestamp, field_origin, replaceOne(source, 'restore:', '') AS dev, client_ip, server_ip, upper(db_user) AS du, %s
	FROM global_db_activity_logs FINAL
	WHERE %s
) AS g
INNER JOIN (%s) AS a ON a.dev = g.dev AND a.cip = g.client_ip AND a.sip = g.server_ip AND a.du = g.du
WHERE %s
SETTINGS do_not_merge_across_partitions_select_final = 1`, strings.Join(sel, ", "), accessFillColumnList(), w, accessFactsSQL(), strings.Join(cond, " OR "))
}

func accessFillColumnList() string {
	c := make([]string, len(accessFillFields))
	for i, f := range accessFillFields {
		c[i] = f.col
	}
	return strings.Join(c, ", ")
}

// mergeFieldOrigin adds the newly derived fields to the existing field_origin: "access:a,b" + [c] -> "access:a,b,c" (sorted, no duplicates).
func mergeFieldOrigin(existing, kind string, fields []string) string {
	parts := map[string]map[string]bool{}
	order := []string{}
	add := func(k, f string) {
		if parts[k] == nil {
			parts[k] = map[string]bool{}
			order = append(order, k)
		}
		if f != "" {
			parts[k][f] = true
		}
	}
	for _, seg := range strings.Split(existing, ";") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		k, list, _ := strings.Cut(seg, ":")
		for _, f := range strings.Split(list, ",") {
			add(k, strings.TrimSpace(f))
		}
	}
	for _, f := range fields {
		add(kind, f)
	}
	sort.Strings(order)
	out := make([]string, 0, len(order))
	for _, k := range order {
		fs := make([]string, 0, len(parts[k]))
		for f := range parts[k] {
			fs = append(fs, f)
		}
		sort.Strings(fs)
		out = append(out, k+":"+strings.Join(fs, ","))
	}
	return strings.Join(out, ";")
}

// fillSessionFieldsFromAccess fills the empty fields of restore rows whose session record did not arrive from the access record (single value only).
// whereExtra narrows the scope (recent days in the nightly round; empty in repair). dryRun only counts. Returns: the number of rows and fields filled.
func (gm *GuardiumManager) fillSessionFieldsFromAccess(ctx context.Context, whereExtra string, dryRun bool) (rows int, perField map[string]int, err error) {
	perField = map[string]int{}
	if !fidelityColumnsReady.Load() || !gm.mirrorTableExists(ctx, "ga_gdm_access") {
		return 0, perField, nil
	}
	r, err := gm.Repo.Conn.Query(ctx, accessFillCandidatesSQL(whereExtra))
	if err != nil {
		return 0, perField, fmt.Errorf("erişim kaydı adayları: %w", err)
	}
	var patches []rowPatch
	for r.Next() {
		var logID, origin string
		var ts time.Time
		vals := make([]string, 2*len(accessFillFields))
		dest := []any{&logID, &ts, &origin}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := r.Scan(dest...); err != nil {
			r.Close()
			return 0, perField, err
		}
		p := rowPatch{LogID: logID, SQLTimestamp: ts, Fields: map[string]string{}}
		var filled []string
		for i, f := range accessFillFields {
			cur, fact := vals[2*i], vals[2*i+1]
			if cur == "" && fact != "" {
				p.Fields[f.col] = fact
				filled = append(filled, f.col)
				perField[f.col]++
			}
		}
		if len(filled) == 0 {
			continue
		}
		p.Fields["field_origin"] = mergeFieldOrigin(origin, "access", filled)
		patches = append(patches, p)
	}
	r.Close()
	if err := r.Err(); err != nil {
		return 0, perField, err
	}
	if dryRun {
		return len(patches), perField, nil
	}
	const chunk = 5000
	for i := 0; i < len(patches); i += chunk {
		end := min(i+chunk, len(patches))
		n, werr := gm.rewriteRowsWithPatches(ctx, patches[i:end], true)
		rows += n
		if werr != nil {
			return rows, perField, fmt.Errorf("erişim kaydından doldurma yazılamadı: %w", werr)
		}
	}
	if rows > 0 {
		log.Printf("[restore-access-fill] %d rows completed from the access record (%v)", rows, perField)
	}
	return rows, perField, nil
}

// loginColOrEmpty returns the login_succeeded column name if the column exists, otherwise an empty-text expression (so the query does not fail on the old schema).
func loginColOrEmpty() string {
	if fidelityColumnsReady.Load() {
		return "toString(login_succeeded)"
	}
	return "''"
}

// backfillVictimCond is the condition of the backfill candidates: backfillVictimWhere and, if sessions are pulled from the Guardium API, the archive rows whose session
// start stayed empty and whose session has been pulled (these rows do not match the old condition because their server type/port is filled).
func (gm *GuardiumManager) backfillVictimCond(ctx context.Context) string {
	if !gm.mirrorTableExists(ctx, "guardium_sessions") {
		return backfillVictimWhere
	}
	// When a session pulled from the API exists, E7's 7-day limit does not apply: the session may have been opened months/years ago or closed later (rows with an empty start
	// and rows whose end arrives later are candidates at any age; matching is still done with the same device + the single session that covers the event).
	return "(" + backfillVictimWhere + " OR (request_type = 'DB_SQL' AND startsWith(source, 'restore:') AND (" +
		"(session_start = '' AND session_id IN (SELECT session_id FROM guardium_sessions)) OR " +
		"(session_end = '' AND session_id IN (SELECT session_id FROM guardium_sessions WHERE session_end != '')))))"
}

// recentRestoreMonthsCond is the condition for restore rows written in the last 3 days: the month partitions (so the FINAL read stays limited to those months; restoring an old
// archive brings in old months) and the write time. Empty if there are no rows.
func (gm *GuardiumManager) recentRestoreMonthsCond(ctx context.Context) string {
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT DISTINCT toYYYYMM(sql_timestamp) FROM global_db_activity_logs
		WHERE received_at >= now() - INTERVAL 3 DAY AND startsWith(source, 'restore:')`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var months []string
	for rows.Next() {
		var m uint32
		if rows.Scan(&m) == nil && m > 0 {
			months = append(months, fmt.Sprintf("%d", m))
		}
	}
	if len(months) == 0 {
		return ""
	}
	sort.Strings(months)
	// Only rows written in recent days: the nightly round does not repair history on its own (repairing history is a separate, approved job: all=true).
	return "toYYYYMM(sql_timestamp) IN (" + strings.Join(months, ", ") + ") AND received_at >= now() - INTERVAL 3 DAY"
}

// completeRestoreSessionFields completes the session fields of archive rows: first the session sources (archive session, another row of the same session, error record,
// session pulled from the Guardium API: backfillEnrichment), then the remaining empty fields from the access record (single value). all=false: only the months of restore
// rows written in recent days; all=true: all restore rows (repair).
func (gm *GuardiumManager) completeRestoreSessionFields(ctx context.Context, trigger string, all bool) {
	t0 := time.Now()
	fixed, err := gm.backfillEnrichment(ctx)
	if err != nil {
		log.Printf("[restore-session-fields] %s: completion from the session sources: %v", trigger, err)
	}
	scope := ""
	if !all {
		if scope = gm.recentRestoreMonthsCond(ctx); scope == "" {
			if fixed > 0 {
				log.Printf("[restore-session-fields] %s: %d rows completed from the session source (%s)", trigger, fixed, time.Since(t0).Round(time.Millisecond))
			}
			return
		}
	}
	n, per, aerr := gm.fillSessionFieldsFromAccess(ctx, scope, false)
	if aerr != nil {
		log.Printf("[restore-session-fields] %s: completion from the access record: %v", trigger, aerr)
	}
	if fixed > 0 || n > 0 {
		log.Printf("[restore-session-fields] %s: session source %d, access record %d rows (%v) - %s", trigger, fixed, n, per, time.Since(t0).Round(time.Millisecond))
	}
}

// fieldOriginRowKey is the hidden key, in the report row (not in the column list), of the derived fields; the UI shows a
// "derived" badge next to those fields. Because it does not enter the column list, the format of exported files does not change.
const fieldOriginRowKey = "_qs_field_origin"

// fieldOriginExpr selects the field_origin column if it exists, otherwise empty text.
func fieldOriginExpr() string {
	if fidelityColumnsReady.Load() {
		return "toString(field_origin)"
	}
	return "''"
}

// sessionLoginExpr is the session login result a row carries: login_succeeded, otherwise the succeeded of the session row (SESSION_CONNECT).
func sessionLoginExpr() string {
	if !fidelityColumnsReady.Load() {
		return "if(request_type = 'SESSION_CONNECT', toString(succeeded), '')"
	}
	return "if(toString(login_succeeded) != '', toString(login_succeeded), if(request_type = 'SESSION_CONNECT', toString(succeeded), ''))"
}

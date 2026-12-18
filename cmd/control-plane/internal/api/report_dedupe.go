// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"reflect"
	"sort"
	"strings"
)

// 2.0.140: duplicate reports doing the same job in the default report list were reduced to one (the owner's decision "Reduce to one"; docs/testing/2.0.140/reports-decisions.md).
// The surviving report (Survivor) keeps its name; the removed report (Old):
//   - was taken out of the seeds (absent on a new installation),
//   - on an existing installation is removed with a single startup step (report_dedupe_2_0_140; locked, re-runnable, safe in a cluster) and
//     everything linked (scheduled deliveries, report alarms, compliance check customizations) is redirected to the surviving report,
//   - if the customer CHANGED the report it is not removed: it stays as the customer's own report under the name "<name> (özel kopya)", everything linked follows the copy,
//   - the old name is written to report_aliases: the old deep link (/reports?open=<name>), the old API client and the run request open the surviving report (or the copy).
//
// "No feature is lost": the default columns of the surviving report also include the columns of the merged report; the merged report's own filter (e.g. SQL Detayı's
// "SQL with text" filter) is copied to the linked delivery/alarm's own filter set, so the rows they return do not change.

const (
	dedupeKey2140     = "report_dedupe_2_0_140"
	retiredCopySuffix = " (özel kopya)"
)

type retiredReport struct {
	Old, Survivor string
	Core          bool // defined in code (no definition row): hidden; if changed (saved filter/column order) it stays
}

var retiredReports2140 = []retiredReport{
	{Old: "Oturum ve Bağlantılar", Survivor: sessionsReportName},
	{Old: "SQL Detayı", Survivor: sqlAllReportName},
	{Old: legacySensitiveReportName, Survivor: sensitiveGroupsReportName},
	{Old: legacySensitiveReportOld, Survivor: sensitiveGroupsReportName},
	{Old: "Guardium Activity Audit (Tüm Veritabanı Aktiviteleri)", Survivor: allActivityName},
	{Old: "Guardium DB User Activity (Kullanıcı Dağılımı)", Survivor: userSummaryName},
	{Old: "Qubesight Birleşik Rapor (Sessions + Full SQL)", Survivor: allActivityName, Core: true},
	{Old: "Qubesight Sessions", Survivor: sessionsReportName, Core: true},
	{Old: "Qubesight Guardium Logins", Survivor: sessionsReportName, Core: true},
	{Old: "Qubesight Full Sql", Survivor: sqlAllReportName, Core: true},
}

// retiredCoreReport: whether the name is a code-defined report that was removed (Restore ready templates does not bring these back).
func retiredCoreReport(name string) bool {
	k := reportNameKey(name)
	for _, r := range retiredReports2140 {
		if r.Core && reportNameKey(r.Old) == k {
			return true
		}
	}
	return false
}

// retiredReportSurvivor: the (static) surviving report of a removed report.
func retiredReportSurvivor(name string) (string, bool) {
	k := reportNameKey(name)
	for _, r := range retiredReports2140 {
		if reportNameKey(r.Old) == k {
			return r.Survivor, true
		}
	}
	return "", false
}

func rcol(c ...string) []string { return c }

// retiredShipped2140: the shipped definitions of the removed templates (FROZEN; since they were taken out of the seed they stay here). The question of whether the customer changed one
// is answered by matching the stored definition field by field with one of these.
func retiredShipped2140() map[string][]ReportDefinition {
	oldSQLCols := rcol("sql_timestamp", "db_user", "os_user", "client_ip", "source_program", "db_name", "verb", "objects", "succeeded", "event_count", "sql_query", "session_id")
	sess := []ReportDefinition{
		{Name: "Oturum ve Bağlantılar", Columns: rcol("time", "session_id", "db_user", "os_user", "client_ip", "client_hostname", "server_ip", "server_hostname", "source_program", "db_name", "service_name", "succeeded"),
			Sort: ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d", SavedParams: []GuardiumReportParamItem{p("login_attempt", "=all")}},
		{Name: "Oturum ve Bağlantılar", Columns: rcol("time", "session_id", "db_user", "os_user", "client_ip", "client_hostname", "server_ip", "server_hostname", "source_program", "db_name", "service_name"),
			Sort: ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d"},
		{Name: "Oturum ve Bağlantılar", Columns: templateOldServerCols2127["Oturum ve Bağlantılar"], Sort: ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d"},
	}
	sqlv := []ReportDefinition{
		{Name: "SQL Detayı", Columns: rcol("time", "db_user", "db_name", "verb", "objects", "sql_query", "records_affected", "response_time", "error"),
			Sort: ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d", SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("sql_query", `~\S`)}},
		{Name: "SQL Detayı", Columns: rcol("time", "db_user", "db_name", "verb", "objects", "sql_query", "records_affected", "response_time", "error"),
			Sort: ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d"},
	}
	sens := []ReportDefinition{{Columns: oldSQLCols, Sort: ReportSort{Column: "sql_timestamp", Order: "DESC"}, TimeRange: "7d",
		SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("objects", sensitiveRE)}}}
	return map[string][]ReportDefinition{
		reportNameKey("Oturum ve Bağlantılar"):   sess,
		reportNameKey("SQL Detayı"):              sqlv,
		reportNameKey(legacySensitiveReportName): sens,
		reportNameKey(legacySensitiveReportOld):  sens,
		reportNameKey("Guardium Activity Audit (Tüm Veritabanı Aktiviteleri)"): {{
			Columns: rcol("time", "sql_timestamp", "received_at", "sender_ip", "client_ip", "db_user", "db_name", "service_name", "sql_query", "verb", "objects", "succeeded", "session_id"),
			Sort:    ReportSort{Column: "time", Order: "DESC"}, TimeRange: "30d", Limit: 100}},
		reportNameKey("Guardium DB User Activity (Kullanıcı Dağılımı)"): {{
			IsAggregated: true, GroupBy: []string{"db_user"}, Aggregations: []ReportAggregation{{Func: "COUNT", Alias: "total_count"}},
			Sort: ReportSort{Column: "total_count", Order: "DESC"}, TimeRange: "30d", Limit: 50}},
	}
}

// survivorUpgrades2140: the 2.0.139 definition of the surviving reports (if unchanged it is replaced with the new one: new columns / row-session mode).
func survivorUpgrades2140() map[string][]ReportDefinition {
	oldSess := rcol("sql_timestamp", "db_user", "os_user", "client_ip", "client_hostname", "source_program", "server_ip", "db_name", "service_name", "session_start", "session_end", "succeeded", "session_id")
	return map[string][]ReportDefinition{
		reportNameKey(sessionsReportName): {
			{Columns: oldSess, Sort: ReportSort{Column: "sql_timestamp", Order: "DESC"}, TimeRange: "7d", SavedParams: []GuardiumReportParamItem{p("login_attempt", "=all")}},
			{Columns: templateOldSessCols2075, Sort: ReportSort{Column: "sql_timestamp", Order: "DESC"}, TimeRange: "7d", SavedParams: templateOldParams2075[sessionsReportName]},
		},
		reportNameKey(sqlAllReportName): {
			{Columns: rcol("sql_timestamp", "db_user", "os_user", "client_ip", "source_program", "db_name", "verb", "objects", "succeeded", "event_count", "sql_query", "session_id"),
				Sort: ReportSort{Column: "sql_timestamp", Order: "DESC"}, TimeRange: "7d", SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly)}},
		},
	}
}

func normSortCol(c string) string {
	if c == "time" {
		return "sql_timestamp"
	}
	return c
}

func paramSet(ps []GuardiumReportParamItem) string {
	out := make([]string, 0, len(ps))
	for _, x := range ps {
		out = append(out, x.Key+"\x00"+x.Value)
	}
	sort.Strings(out)
	return strings.Join(out, "\x01")
}

func emptyEq(a, b interface{}) bool {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	if va.Len() == 0 && vb.Len() == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

// matchesShipped: does the stored definition match one of the shipped versions field by field (columns, filters, sort, summary/grouping and known default ranges;
// description and limit are ignored). If not, the customer changed it.
func matchesShipped(cur ReportDefinition, name string, variants []ReportDefinition) bool {
	if len(variants) == 0 {
		return false
	}
	anyOf := func(match func(v ReportDefinition) bool) bool {
		for _, v := range variants {
			if match(v) {
				return true
			}
		}
		return false
	}
	curCols := normTimeCols2127(cur.Columns)
	if !anyOf(func(v ReportDefinition) bool { return emptyEq(curCols, normTimeCols2127(v.Columns)) }) {
		return false
	}
	if !anyOf(func(v ReportDefinition) bool { return paramSet(cur.SavedParams) == paramSet(v.SavedParams) }) {
		return false
	}
	if !anyOf(func(v ReportDefinition) bool {
		return normSortCol(cur.Sort.Column) == normSortCol(v.Sort.Column) && strings.EqualFold(cur.Sort.Order, v.Sort.Order)
	}) {
		return false
	}
	if !anyOf(func(v ReportDefinition) bool {
		return cur.Summary == v.Summary && cur.IsAggregated == v.IsAggregated && emptyEq(cur.GroupBy, v.GroupBy) && emptyEq(cur.Aggregations, v.Aggregations)
	}) {
		return false
	}
	ranges := map[string]bool{"": true, "24h": true, "7d": true, "30d": true}
	if r, ok := templateOldRanges2075[name]; ok {
		ranges[r] = true
	}
	for _, v := range variants {
		ranges[v.TimeRange] = true
	}
	return ranges[normalizeReportTimeRange(cur.TimeRange)] || ranges[cur.TimeRange]
}

// Retire2140Result: the result of the step (for log and test).
type Retire2140Result struct {
	Merged       []string          // removed (merged into the survivor) reports
	KeptAsCopy   map[string]string // old name -> the customer's copy
	KeptCore     []string          // changed code-defined reports (stayed as they are)
	Skipped      []string          // no surviving report (the customer deleted it): not touched
	Upgraded     []string          // kalan raporlardan yenilenenler
	Deliveries   int
	Alerts       int
	Compliance   int
	AlreadyDone  bool
	AliasWritten int
}

// EnsureRetiredReports2140: applies the merge above once (per catalog; locked, re-runnable).
func (c *ReportCatalog) EnsureRetiredReports2140(ctx context.Context) (Retire2140Result, error) {
	res := Retire2140Result{KeptAsCopy: map[string]string{}}
	db, err := c.db()
	if err != nil {
		return res, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return res, err
	}
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_catalog_migrations WHERE migration_key = $1)`, dedupeKey2140).Scan(&applied); err != nil {
		return res, err
	}
	if applied {
		res.AlreadyDone = true
		return res, tx.Commit()
	}

	// 1) Surviving reports: if unchanged replace with the new one (identity fixed).
	seeds := map[string]ReportDefinition{}
	for _, d := range defaultAuditReportTemplates() {
		seeds[reportNameKey(d.Name)] = d
	}
	for _, d := range starterReportTemplates() {
		seeds[reportNameKey(d.Name)] = d
	}
	for key, variants := range survivorUpgrades2140() {
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT definition FROM report_definitions WHERE name_key = $1`, key).Scan(&raw); err != nil {
			continue
		}
		var cur ReportDefinition
		if json.Unmarshal(raw, &cur) != nil || !matchesShipped(cur, cur.Name, variants) {
			continue
		}
		next, ok := seeds[key]
		if !ok {
			continue
		}
		next.ID = cur.ID
		next, err = normalizeReportDefinition(next)
		if err != nil {
			return res, err
		}
		data, err := json.Marshal(next)
		if err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE report_definitions SET definition = $1, updated_at = NOW() WHERE name_key = $2`, data, key); err != nil {
			return res, err
		}
		res.Upgraded = append(res.Upgraded, cur.Name)
	}

	shipped := retiredShipped2140()
	for _, r := range retiredReports2140 {
		oldKey, survKey := reportNameKey(r.Old), reportNameKey(r.Survivor)
		// If there is no surviving report (the customer deleted it) the old report is not touched.
		var survRaw []byte
		if err := tx.QueryRowContext(ctx, `SELECT definition FROM report_definitions WHERE name_key = $1`, survKey).Scan(&survRaw); err != nil {
			if err != sql.ErrNoRows {
				return res, err
			}
			res.Skipped = append(res.Skipped, r.Old)
			continue
		}
		var surv ReportDefinition
		if err := json.Unmarshal(survRaw, &surv); err != nil {
			return res, err
		}
		var curRaw []byte
		hasRow := true
		if err := tx.QueryRowContext(ctx, `SELECT definition FROM report_definitions WHERE name_key = $1`, oldKey).Scan(&curRaw); err != nil {
			if err != sql.ErrNoRows {
				return res, err
			}
			hasRow = false
		}
		target, reason := surv.Name, "merged"
		var old ReportDefinition
		switch {
		case r.Core:
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM guardium_report_saved_params WHERE lower(report_name) = $1`, oldKey).Scan(&n); err != nil {
				return res, err
			}
			if n > 0 {
				res.KeptCore = append(res.KeptCore, r.Old) // the customer has a saved filter/column order: stays as it is
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO report_deleted_names (name_key) VALUES ($1) ON CONFLICT DO NOTHING`, oldKey); err != nil {
				return res, err
			}
		case hasRow:
			if err := json.Unmarshal(curRaw, &old); err != nil {
				return res, err
			}
			if matchesShipped(old, r.Old, shipped[oldKey]) {
				if _, err := tx.ExecContext(ctx, `DELETE FROM report_definitions WHERE name_key = $1`, oldKey); err != nil {
					return res, err
				}
			} else {
				// The customer changed it: it stays as their own report.
				copyName := r.Old + retiredCopySuffix
				for i := 2; ; i++ {
					var exists bool
					if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_definitions WHERE name_key = $1)`, reportNameKey(copyName)).Scan(&exists); err != nil {
						return res, err
					}
					if !exists {
						break
					}
					copyName = fmt.Sprintf("%s%s %d", r.Old, retiredCopySuffix, i)
				}
				old.Name = copyName
				data, err := json.Marshal(old)
				if err != nil {
					return res, err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE report_definitions SET name = $1, name_key = $2, definition = $3, updated_at = NOW() WHERE name_key = $4`,
					copyName, reportNameKey(copyName), data, oldKey); err != nil {
					return res, err
				}
				target, reason = copyName, "kept_as_copy"
				res.KeptAsCopy[r.Old] = copyName
			}
		}
		if reason == "merged" {
			res.Merged = append(res.Merged, r.Old)
		}
		// Redirect the linked items. The merged report's own filters (keys the survivor does not have) are added to the linked record's filter set.
		var extra []GuardiumReportParamItem
		if reason == "merged" && hasRow && !r.Core {
			have := map[string]bool{}
			for _, sp := range surv.SavedParams {
				have[sp.Key] = true
			}
			for _, sp := range old.SavedParams {
				if !have[sp.Key] {
					extra = append(extra, sp)
				}
			}
		}
		dn, an, cn, err := repointReportRefs(ctx, tx, oldKey, target, reason, surv, extra)
		if err != nil {
			return res, err
		}
		res.Deliveries, res.Alerts, res.Compliance = res.Deliveries+dn, res.Alerts+an, res.Compliance+cn
		if _, err := tx.ExecContext(ctx, `INSERT INTO report_aliases (old_key, old_name, target_name, reason) VALUES ($1, $2, $3, $4)
			ON CONFLICT (old_key) DO UPDATE SET target_name = EXCLUDED.target_name, reason = EXCLUDED.reason`, oldKey, r.Old, target, reason); err != nil {
			return res, err
		}
		res.AliasWritten++
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_catalog_migrations (migration_key) VALUES ($1) ON CONFLICT DO NOTHING`, dedupeKey2140); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	invalidateReportsCache()
	InvalidateReportExecCache()
	if len(res.Merged)+len(res.KeptAsCopy)+len(res.KeptCore) > 0 {
		log.Printf("[reports] 2.0.140 duplicate report cleanup: %d reports merged into the survivor, %d customer copies remain, %d modified built-in reports kept; %d deliveries, %d alerts, %d compliance customizations redirected",
			len(res.Merged), len(res.KeptAsCopy), len(res.KeptCore), res.Deliveries, res.Alerts, res.Compliance)
	}
	return res, nil
}

// repointReportRefs: redirects the scheduled deliveries, report alarms and compliance check customizations that carry the old name to the target.
// Returns: the number of redirected deliveries, alarms and compliance customizations.
func repointReportRefs(ctx context.Context, tx *sql.Tx, oldKey, target, reason string, surv ReportDefinition, extra []GuardiumReportParamItem) (int, int, int, error) {
	mergeParams := func(raw []byte) ([]byte, error) {
		var cur []GuardiumReportParamItem
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &cur); err != nil {
				return nil, err
			}
		}
		have := map[string]bool{}
		for _, x := range cur {
			have[x.Key] = true
		}
		for _, x := range extra {
			if !have[x.Key] {
				cur = append(cur, x)
			}
		}
		if cur == nil {
			cur = []GuardiumReportParamItem{}
		}
		return json.Marshal(cur)
	}
	// A report that moves to row mode (the session report) produces different headers: the delivery's old column selection cannot be applied, it becomes "all columns".
	resetColumns := reason == "merged" && surv.Summary != ""

	var dn, an, cn int
	rows, err := tx.QueryContext(ctx, `SELECT id, params FROM report_deliveries WHERE lower(btrim(report_name)) = $1`, oldKey)
	if err != nil {
		return 0, 0, 0, err
	}
	type idParams struct {
		id  int64
		raw []byte
	}
	var dels []idParams
	for rows.Next() {
		var x idParams
		if err := rows.Scan(&x.id, &x.raw); err != nil {
			rows.Close()
			return 0, 0, 0, err
		}
		dels = append(dels, x)
	}
	rows.Close()
	for _, x := range dels {
		merged, err := mergeParams(x.raw)
		if err != nil {
			return 0, 0, 0, err
		}
		q := `UPDATE report_deliveries SET report_name = $1, params = $2, updated_at = NOW() WHERE id = $3`
		if resetColumns {
			q = `UPDATE report_deliveries SET report_name = $1, params = $2, columns = '[]'::jsonb, updated_at = NOW() WHERE id = $3`
		}
		if _, err := tx.ExecContext(ctx, q, target, merged, x.id); err != nil {
			return 0, 0, 0, err
		}
		dn++
	}

	rows, err = tx.QueryContext(ctx, `SELECT id, params FROM report_alerts WHERE lower(btrim(report_name)) = $1`, oldKey)
	if err != nil {
		return 0, 0, 0, err
	}
	var als []idParams
	for rows.Next() {
		var x idParams
		if err := rows.Scan(&x.id, &x.raw); err != nil {
			rows.Close()
			return 0, 0, 0, err
		}
		als = append(als, x)
	}
	rows.Close()
	survJSON, err := json.Marshal(surv)
	if err != nil {
		return 0, 0, 0, err
	}
	for _, x := range als {
		merged, err := mergeParams(x.raw)
		if err != nil {
			return 0, 0, 0, err
		}
		// The snapshot is also converted to the surviving report's current definition: the alarm now counts that report's rows.
		if reason == "merged" {
			if _, err := tx.ExecContext(ctx, `UPDATE report_alerts SET report_name = $1, source_report_id = $2, definition = $3, params = $4, updated_at = NOW() WHERE id = $5`,
				target, surv.ID, survJSON, merged, x.id); err != nil {
				return 0, 0, 0, err
			}
		} else {
			// The customer's copy: only the name changes in the snapshot (its definition is the same as the copy's).
			if _, err := tx.ExecContext(ctx, `UPDATE report_alerts SET report_name = $1::text, definition = CASE WHEN definition IS NULL THEN NULL ELSE jsonb_set(definition, '{name}', to_jsonb($1::text)) END, updated_at = NOW() WHERE id = $2`,
				target, x.id); err != nil {
				return 0, 0, 0, err
			}
		}
		an++
	}

	targetEN := builtinReportNameEN(target)
	for _, field := range []string{"evidence_report", "exception_report"} {
		res, err := tx.ExecContext(ctx, `UPDATE compliance_control_overrides SET override = jsonb_set(override, ARRAY[$2::text], to_jsonb($1::text)), updated_at = NOW()
			WHERE lower(btrim(override->>$2)) = $3`, target, field, oldKey)
		if err != nil {
			return 0, 0, 0, err
		}
		n, _ := res.RowsAffected()
		cn += int(n)
		if n > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE compliance_control_overrides SET override = CASE WHEN $1::text = '' THEN override - $2::text ELSE jsonb_set(override, ARRAY[$2::text], to_jsonb($1::text)) END
				WHERE lower(btrim(override->>$3)) = lower(btrim($4)) AND jsonb_exists(override, $2::text)`, targetEN, field+"_en", field, target); err != nil {
				return 0, 0, 0, err
			}
		}
	}
	return dn, an, cn, nil
}

// ResolveAlias: gives the currently valid name for the old name of a removed report. If the old name is still a real definition row (the customer made a new report with the same name) no mapping is done.
func (c *ReportCatalog) ResolveAlias(ctx context.Context, name string) (string, bool) {
	key := reportNameKey(name)
	if key == "" {
		return "", false
	}
	db, err := c.db()
	if err != nil {
		return "", false
	}
	var target string
	var live bool
	if err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT target_name FROM report_aliases WHERE old_key = $1), ''),
		EXISTS(SELECT 1 FROM report_definitions WHERE name_key = $1)`, key).Scan(&target, &live); err != nil || target == "" || live {
		return "", false
	}
	return target, true
}

// Aliases: the whole old name -> current name mapping (for the report list response and the UI deep links).
func (c *ReportCatalog) Aliases(ctx context.Context) map[string]string {
	out := map[string]string{}
	db, err := c.db()
	if err != nil {
		return out
	}
	rows, err := db.QueryContext(ctx, `SELECT a.old_name, a.target_name FROM report_aliases a
		WHERE NOT EXISTS (SELECT 1 FROM report_definitions d WHERE d.name_key = a.old_key)`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var o, t string
		if rows.Scan(&o, &t) == nil {
			out[o] = t
		}
	}
	return out
}

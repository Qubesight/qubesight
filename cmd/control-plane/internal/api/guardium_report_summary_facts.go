// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"

	"github.com/qubesight/control-plane/internal/db"
)

// User Activity Summary, over a long range from the dashboard summary (dash_facts_hourly). Grouping the whole history by user from the raw table exceeded the 50 s query limit
// in the lab (2.0.38: "user producing the most activity" -> "Open in report", no filter, from 2020 to today). The summary keeps the same
// counts in an hourly breakdown: sessions and logins (SESSION_CONNECT + success), SQL executions and command class (sum of event_count = execs),
// failed SQL, errors (EXCEPTION and the LOGIN_FAILED the summary derives), alarms, distinct client IPs. The only difference is first/last seen: it is at hour
// precision and is stated in the response.
//
// The fast path is used only when: the summary type is "user"; the range is longer than summaryFactsMinSpan; every filter has an exact counterpart in the summary
// (user, client IP, database, source; factsExactPred); there is no search and no "full SQL only". Otherwise it is computed from the raw table.

const summaryFactsMinSpan = 31 * 24 * time.Hour

// summaryFactsMaxLag: if the cursor of the dashboard summary lags the newest row of the raw table by this much, the summary is not considered current.
const summaryFactsMaxLag = 15 * time.Minute

// factsFresh: is the dashboard summary current? false if the cursor (last processed received_at) lags the newest received_at of the raw table by more than summaryFactsMaxLag
// (the summary is stuck or a large restore is being processed) or if there are days in the repair queue: the report is computed from the raw table.
func (gm *GuardiumManager) factsFresh(ctx context.Context) bool {
	wm, _, err := gm.dashCheckpoint(ctx)
	if err != nil || wm <= 0 {
		return false
	}
	var rawMax int64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT toUnixTimestamp64Milli(max(received_at)) FROM global_db_activity_logs").Scan(&rawMax); err != nil {
		return false
	}
	if rawMax-wm > summaryFactsMaxLag.Milliseconds() {
		return false
	}
	pending, err := gm.dashRepairPending(ctx)
	return err == nil && len(pending) == 0
}

// factsExactPred: the exact (not superset) counterpart of the report filter in the dashboard summary. ok=false: the filter cannot be computed from the summary.
func factsExactPred(cleanK, op, operand string, members []string) (string, []any, bool) {
	var col string
	switch cleanK {
	case "dbusername", "dbuser", "dbuserlike", "user":
		col = "toString(db_user)"
	case "clientip", "clientiplike":
		col = "toString(client_ip)"
	case "databasename", "dbname":
		col = "toString(db_name)"
	case "requesttype":
		// Only SQL executions ("Open in report" of the question-answering): the request type of the summary is the raw value on these rows. Other values may be
		// the derived LOGIN_FAILED in the summary (login_failed.go): not exact.
		if op == "regex" && operand == strings.TrimPrefix(sqlOnly, "~") {
			return "request_type IN ('DB_SQL','DB_ACCESS')", nil, true
		}
		return "", nil, false
	case "commandclass":
		// Command class of SQL events: the rollup stores it in cls (same expression as the report's command_class). Exact only next to the SQL-only
		// request type (cls is empty on other rows): the caller checks that (factsExactNeedsSQLOnly).
		col = "toString(cls)"
	case "commands", "sqlverb", "verb":
		// The STORED verb. The report matches the effective verb, which differs on some restore rows: the caller runs verbFactsSafe (factsExactVerbKey).
		col = "toString(verb)"
	default:
		return "", nil, false
	}
	if factsExactNeedsSQLOnly(cleanK) {
		return factsExactMatch(col, op, operand, members)
	}
	var c []string
	var a []interface{}
	appendColumnPredicate(&c, &a, col, op, operand, members)
	if len(c) != 1 {
		return "", nil, false
	}
	return c[0], a, true
}

// factsExactNeedsSQLOnly: filters whose facts column is filled only on SQL events (cls, verb of the facts are the SQL event's): the count may use the facts
// only when the report also has the SQL-only request type filter.
func factsExactNeedsSQLOnly(cleanK string) bool {
	return cleanK == "commandclass" || factsExactVerbKey(cleanK)
}

// factsExactVerbKey: the report filter keys that match the verb (effective verb in the raw table, stored verb in the facts).
func factsExactVerbKey(cleanK string) bool {
	return cleanK == "commands" || cleanK == "sqlverb" || cleanK == "verb"
}

// factsExactMatch: the exact predicate of a class / verb filter on col. A regex is the last clause appendColumnPredicate emits (match(col, ciRegex)); the clauses
// before it are cheap supersets that only speed the raw scan up, so the facts use the match alone. Other operators must give one clause.
func factsExactMatch(col, op, operand string, members []string) (string, []any, bool) {
	if op == "regex" {
		return "match(" + col + ", ?)", []any{ciRegex(operand)}, true
	}
	var c []string
	var a []interface{}
	appendColumnPredicate(&c, &a, col, op, operand, members)
	if len(c) != 1 {
		return "", nil, false
	}
	return c[0], a, true
}

// summaryFactsUserSelects: the User Activity Summary columns (same order as summarySpecFor("user")), with the summary table expressions.
func summaryFactsUserSelects() []string {
	sql := "request_type IN ('DB_SQL','DB_ACCESS')"
	cls := func(c string) string { return "sumIf(execs, " + sql + " AND cls = '" + c + "')" }
	hourFmt := func(e string) string { return "formatDateTime(" + e + ", '%F %H:00', '" + db.DisplayZone() + "')" }
	return []string{"if(db_user = '', '—', toString(db_user))",
		"sumIf(events, request_type = 'SESSION_CONNECT')",
		"sumIf(events, request_type = 'SESSION_CONNECT' AND succeeded = 'TRUE')",
		"sumIf(events, request_type = 'SESSION_CONNECT' AND succeeded = 'FALSE')",
		"sumIf(execs, " + sql + ")",
		cls("SELECT"), cls("DML"), cls("DDL"), cls("DCL"),
		"sumIf(execs, " + sql + " AND succeeded IN ('FALSE','PARTIAL'))",
		"sumIf(events, request_type IN ('EXCEPTION','LOGIN_FAILED'))",
		"sumIf(events, request_type = 'POLICY_VIOLATION')",
		"uniqExactIf(client_ip, client_ip != '')",
		hourFmt("min(hour)"), hourFmt("max(hour)")}
}

// respondSummaryFromFacts: if conditions allow, writes the summary report from the dashboard summary and returns true; if not, writes nothing.
func (gm *GuardiumManager) respondSummaryFromFacts(w http.ResponseWriter, ctx context.Context, req GuardiumReportExecuteRequest, def *ReportDefinition,
	conds []string, args []any, fromStr, toStr string, fetchSize, indexFrom int, tStart time.Time) bool {
	if def == nil || def.Summary != "user" {
		return false
	}
	from, err1 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(fromStr))
	to, err2 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(toStr))
	if err1 != nil || err2 != nil || to.Sub(from) < summaryFactsMinSpan {
		return false
	}
	spec, ok := summarySpecFor("user")
	if !ok || !gm.factsFresh(ctx) {
		return false
	}
	where := []string{"hour >= toStartOfHour(toDateTime(?)) AND hour <= toDateTime(?)", "request_type NOT LIKE 'GUARDIUM_%'"}
	qargs := append([]any{from, to}, args...)
	where = append(where, conds...)
	whereSQL := "(" + strings.Join(where, ") AND (") + ")"
	sql := "request_type IN ('DB_SQL','DB_ACCESS')"
	order := "sumIf(events, request_type = 'POLICY_VIOLATION') DESC, sumIf(events, request_type IN ('EXCEPTION','LOGIN_FAILED')) DESC, sumIf(execs, " + sql + ") DESC"
	offset := indexFrom - 1
	if offset < 0 {
		offset = 0
	}
	conn := gm.Repo.Conn
	if req.CountOnly {
		var n uint64
		if err := conn.QueryRow(ctx, "SELECT uniqExact(db_user) FROM dash_facts_hourly WHERE "+whereSQL+" SETTINGS max_execution_time = 50", qargs...).Scan(&n); err != nil {
			return false
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "success", "total_count": n, "total_count_exact": true, "duration_ms": time.Since(tStart).Milliseconds()})
		return true
	}
	sel := summaryFactsUserSelects()
	exprs := make([]string, len(sel))
	for i, e := range sel {
		exprs[i] = "toString(" + e + ")"
	}
	q := fmt.Sprintf("SELECT %s FROM dash_facts_hourly WHERE %s GROUP BY db_user ORDER BY %s, db_user LIMIT %d OFFSET %d SETTINGS max_execution_time = 50",
		strings.Join(exprs, ", "), whereSQL, order, fetchSize+1, offset)
	chRows, err := conn.Query(ctx, q, qargs...)
	if err != nil {
		return false // computed from the raw table
	}
	defer chRows.Close()
	var rows []map[string]interface{}
	for chRows.Next() {
		vals := make([]string, len(spec.columns))
		ptrs := make([]interface{}, len(vals))
		for i := range ptrs {
			ptrs[i] = &vals[i]
		}
		if chRows.Scan(ptrs...) != nil {
			continue
		}
		row := make(map[string]interface{}, len(vals))
		for i, c := range spec.columns {
			row[c] = vals[i]
		}
		rows = append(rows, row)
	}
	if chRows.Err() != nil {
		return false
	}
	hasMore := len(rows) > fetchSize
	if hasMore {
		rows = rows[:fetchSize]
	}
	resp := map[string]interface{}{
		"status": "success", "report_name": req.ReportName, "datasource": req.TargetIP, "datasource_name": req.DatasourceName,
		"from_date": fromStr, "to_date": toStr, "duration_ms": time.Since(tStart).Milliseconds(),
		"total_count": offset + len(rows), "total_count_exact": !hasMore, "has_more": hasMore,
		"index_from": indexFrom, "fetch_size": fetchSize, "columns": spec.columns, "data": rows,
		"notice":    "Uzun aralık: sayılar pano özetinden hesaplandı (bütün geçmiş, kilitli arşiv dahil). İlk/Son görülme saat hassasiyetindedir; dakika ve saniye için aralığı 31 günün altına daraltın.",
		"notice_en": "Long range: the counts come from the dashboard summary (all history, locked archive included). First/Last seen are hour-precise; narrow the range below 31 days for minutes and seconds.",
	}
	if len(rows) == 0 {
		resp["message"] = "Seçilen tarih aralığında ve filtre kriterlerinde kayıt bulunamadı."
		resp["message_en"] = "No records found for the selected date range and filter criteria."
	}
	_ = json.NewEncoder(w).Encode(resp)
	return true
}

// reportOpFactsCount: the exact report count may use the facts for class / verb filters (tests switch it off to get the report's own raw definition).
var reportOpFactsCount = true

// verbFactsGuard: one verb filter of a report as the same predicate on the effective verb and on the stored verb (see verbFactsSafe).
type verbFactsGuard struct {
	effCond, storedCond string
	effArgs, storedArgs []any
}

// verbGuardsPass: true when every verb filter of the report gives the same answer on the stored verb as on the effective verb for all rows (so the facts,
// which hold the stored verb, count exactly what the report counts). Only evaluated when the day coverage has a day the facts could answer.
func (gm *GuardiumManager) verbGuardsPass(ctx context.Context, guards []verbFactsGuard) bool {
	if len(guards) == 0 {
		return true
	}
	if p, _ := ctx.Value(coldDaysKey{}).(*coldPrune); p == nil || len(p.exact) == 0 {
		return false
	}
	for _, g := range guards {
		if !gm.verbFactsSafe(ctx, g.effCond, g.effArgs, g.storedCond, g.storedArgs) {
			return false
		}
	}
	return true
}

// factsHybridCount: the exact count of the report. Full days that the summary holds exactly (the exact set of pruning, coldtier_prune.go) are counted from the summary, the remaining days
// (the ends of the range, today, days the summary does not hold or that have an unmerged block file) from the raw table; the total
// equals the report's raw count. Conditions: all filters exact in the summary (exactConds), no search, pruning present in the context. ok=false: not applicable (the raw count is done).
// 2.0.63 lab: the total of the "client 192.0.2.145" report was counting 28 M rows with FINAL.
// archive: whether the archive side contributed to the total (a summary total of a day older than the hot boundary, or an archive file read); the response's "source.archive_read" field uses this.
func (gm *GuardiumManager) factsHybridCount(ctx context.Context, whereSQL string, args []any, exactConds []string, exactArgs []any, fromStr, toStr string) (count uint64, ok bool, archive bool) {
	count, ok, archive, _ = gm.factsHybridCountErr(ctx, whereSQL, args, exactConds, exactArgs, fromStr, toStr)
	return count, ok, archive
}

// factsHybridCountErr: factsHybridCount; err is set only when the raw remainder ran into the context limit (deadline / cancel): then the count is
// neither answered nor handed to another full scan, the caller reports the limit. Every other failure is "not applicable" (ok=false, err=nil).
func (gm *GuardiumManager) factsHybridCountErr(ctx context.Context, whereSQL string, args []any, exactConds []string, exactArgs []any, fromStr, toStr string) (count uint64, ok bool, archive bool, err error) {
	p, _ := ctx.Value(coldDaysKey{}).(*coldPrune)
	if p == nil {
		return 0, false, false, nil
	}
	from, err1 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(fromStr))
	to, err2 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(toStr))
	if err1 != nil || err2 != nil {
		return 0, false, false, nil
	}
	var full []uint32
	isFull := map[string]bool{}
	for d := range p.exact {
		ds, err := time.Parse("20060102", d)
		if err != nil || ds.Before(from) || ds.Add(24*time.Hour-time.Millisecond).After(to) {
			continue
		}
		n, _ := strconv.ParseUint(d, 10, 32)
		full, isFull[d] = append(full, uint32(n)), true
	}
	if len(full) == 0 {
		return 0, false, false, nil
	}
	// If one of the full days counted from the summary is older than the hot boundary (archive scope) the total includes archive information: even if no file is read, the source has an "archive" contribution.
	if a, _ := ctx.Value(srcAcctKey{}).(*sourceAcct); a != nil && a.dec != nil && !a.dec.cutoff.IsZero() {
		cut := a.dec.cutoff.UTC().Format("20060102")
		for d := range isFull {
			if d < cut && !a.dec.days[d] {
				archive = true
				break
			}
		}
	}
	sort.Slice(full, func(i, j int) bool { return full[i] < full[j] })
	rawDays := map[string]bool{}
	for _, m := range []map[string]bool{p.coldDays, p.hotDays, p.blockDays} {
		for d := range m {
			if !isFull[d] {
				rawDays[d] = true
			}
		}
	}
	first, _ := time.Parse("20060102", strconv.FormatUint(uint64(full[0]), 10))
	last, _ := time.Parse("20060102", strconv.FormatUint(uint64(full[len(full)-1]), 10))
	fw := "hour >= ? AND hour < ? AND toYYYYMMDD(hour, 'UTC') IN ?"
	fargs := []any{first, last.Add(24 * time.Hour), full}
	if len(exactConds) > 0 {
		fw += " AND (" + strings.Join(exactConds, ") AND (") + ")"
		fargs = append(fargs, exactArgs...)
	}
	var total uint64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT toUInt64(sum(events)) FROM dash_facts_hourly WHERE "+fw+" SETTINGS max_execution_time = 50", fargs...).Scan(&total); err != nil {
		if ctx.Err() != nil {
			return 0, false, false, ctx.Err()
		}
		return 0, false, false, nil
	}
	if len(rawDays) > 0 {
		nums := make([]string, 0, len(rawDays))
		for d := range rawDays {
			nums = append(nums, d)
		}
		sort.Strings(nums)
		rctx := gm.withColdRange(context.WithValue(ctx, coldDaysKey{}, &coldPrune{coldDays: rawDays, hotCond: dayRangesCond(rawDays), hotDays: rawDays}), fromStr, toStr)
		q := "SELECT count() FROM global_db_activity_logs FINAL WHERE " + whereSQL + " AND toYYYYMMDD(sql_timestamp, 'UTC') IN (" + strings.Join(nums, ",") + ")" +
			" SETTINGS do_not_merge_across_partitions_select_final = 1, max_execution_time = 600"
		var n uint64
		if qerr := gm.Repo.Conn.QueryRow(chmem.Threads(rctx, 4), coldSQL(rctx, q), args...).Scan(&n); qerr != nil {
			if ctx.Err() != nil {
				return 0, false, false, ctx.Err()
			}
			if strings.Contains(qerr.Error(), "TIMEOUT_EXCEEDED") || strings.Contains(qerr.Error(), "Code: 159") {
				return 0, false, false, context.DeadlineExceeded
			}
			return 0, false, false, nil
		}
		total += n
		if coldUsed(rctx) {
			archive = true
		}
	}
	return total, true, archive, nil
}

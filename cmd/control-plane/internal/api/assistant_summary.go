// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Fast answer from the summary table. "When / first / last / how many" questions with no time given used to scan the whole history (including the files in the locked archive):
// 80-150 s on the lab. If the filters are at pattern level only (operation type, SQL command, a name in the SQL; optionally a user)
// the total, first and last time are read instantly from the analysis engine's summaries (qs_sql_template_states, qs_template_entities; filled once including the archive,
// then kept current with an MV). The event list and the detail of the first event are read only from the last and first activity day.
//
// Counting: both the summary and the scan count only SQL executions (DB_SQL/DB_ACCESS); the same definition as the count of the report opened with "Open in report".

type askSummary struct {
	total        uint64
	first, last  time.Time
	byUser       []askBucket
	byVerb       []askBucket
	templateHits int
}

// askSummaryWindow: the window read for the event list and the first event.
const askSummaryWindow = 24 * time.Hour

// summaryFilters: can the plan be answered from the summary? Pattern-level filters (op, sqlN, objtextN) and users are separated; the start of the default
// "last 1 year" window is written to from. Any other filter (explicit time, server, client, database, engine, status, an object in the dictionary)
// is left to the scan.
func summaryFilters(plan askPlan, ignore map[string]bool) (tpl []askFilter, users []string, from time.Time, ok bool) {
	tpl, users, from, _, ok = summaryFiltersWin(plan, ignore)
	return tpl, users, from, ok
}

// summaryFiltersWin: summaryFilters + an explicit time window (2.0.99). An explicit time is answered from the summary only in a user question (when there is no pattern filter) and when both ends
// are aligned to an hour boundary (the hourly dashboard summary counts the range without splitting; the "look further back" range is like this: start of the first day
// -> window start - 1 s). to is inclusive (the report filters with <=); in the summary hour < to+1s.
func summaryFiltersWin(plan askPlan, ignore map[string]bool) (tpl []askFilter, users []string, from, toEnd time.Time, ok bool) {
	explicit := false
	for _, f := range plan.Filters {
		if ignore[f.Key] {
			continue
		}
		switch {
		case f.Key == "time" && f.auto:
			from = f.from
		case f.Key == "time":
			end := f.to.Add(time.Second)
			if !f.from.Truncate(time.Hour).Equal(f.from) || !end.Truncate(time.Hour).Equal(end) {
				return nil, nil, from, toEnd, false
			}
			from, toEnd, explicit = f.from, end, true
		case f.Key == "user":
			if len(f.args) != 1 {
				return nil, nil, from, toEnd, false
			}
			u, isList := f.args[0].([]string)
			if !isList {
				return nil, nil, from, toEnd, false
			}
			users = u
		case f.Key == "op" || strings.HasPrefix(f.Key, "sql") || strings.HasPrefix(f.Key, "objtext"):
			tpl = append(tpl, f)
		default:
			return nil, nil, from, toEnd, false
		}
	}
	if explicit && (len(tpl) > 0 || len(users) == 0) {
		return nil, nil, from, toEnd, false // the pattern summary has no time dimension: the explicit range is scanned
	}
	// A user alone is enough too ("when did alexadmin last do activity": on the 2.0.34 lab the whole history was scanned, 94 s).
	return tpl, users, from, toEnd, len(tpl) > 0 || len(users) > 0
}

func (s *AssistantService) summaryReady(ctx context.Context) bool {
	var done uint64
	err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT uniqExact(name) FROM activity_migrations WHERE name IN (?, ?)`, sqlTemplateBackfill, templateEntitiesBackfill).Scan(&done)
	return err == nil && done == 2
}

// summaryLookup: the patterns the filters match and (if there is a user) those users' events in these patterns. ok=false: there is no summary or it
// could not be read, fall back to the scan path.
//
// Window (2.0.98, no "all time"): only a user question is filtered by the window in the dashboard summary (hourly, the window at a UTC day start).
// The pattern summary has no time dimension (the whole history per pattern): if the first matching event is inside the window all the events are inside and
// the count is exactly right; if there is an older event the summary cannot know the window's count, and it falls back to the scan path (last 1 year, same as the report).
func (s *AssistantService) summaryLookup(ctx context.Context, plan askPlan, ignore map[string]bool) (askSummary, bool) {
	var out askSummary
	tpl, users, winFrom, winEnd, ok := summaryFiltersWin(plan, ignore)
	factsOnly := len(tpl) == 0 && len(users) > 0 // user only: the dashboard summary is enough, the pattern summary is not needed
	if !ok || (!factsOnly && !s.summaryReady(ctx)) {
		return out, false
	}
	// The conditions in the scan use only the verb and sql_query columns: when the pattern's sample SQL is given as sql_query it works as is.
	conds := []string{"sql_events > 0"}
	var args []any
	for _, f := range tpl {
		if f.tplCond != "" {
			conds, args = append(conds, f.tplCond), append(args, f.tplArgs...)
			continue
		}
		conds, args = append(conds, f.cond), append(args, f.args...)
	}
	tplQ := `SELECT template_hash, verb, toUInt64(sql_events) AS n, first_seen, last_seen
		FROM (SELECT template_hash, verb, sample AS sql_query, sql_events, errors, violations, first_seen, last_seen FROM (` + sqlTemplateView + `))
		WHERE ` + strings.Join(conds, " AND ")
	conn := s.a.GM.Repo.Conn
	// Coverage proof (2.0.140 lab round 5/6): the digest holds no SQL events without text (empty sql_query, e.g. SYS GRANTs, 40k rows on 11-26);
	// the facts hold them and the report counts them. For an operation-filter question the digest answers only when its total equals the facts total
	// of the same filter; otherwise the scan (same definition as the report) answers.
	var opOnly []askFilter
	for _, f := range tpl {
		if f.Key == "op" {
			opOnly = append(opOnly, f)
		}
	}
	guardOps := len(opOnly) == len(tpl) && len(opOnly) > 0
	verbs, perUser := map[string]uint64{}, map[string]uint64{}
	add := func(user, verb string, n uint64, first, last time.Time) {
		out.total += n
		out.templateHits++
		verbs[verb] += n
		if user != "" {
			perUser[user] += n
		}
		if out.first.IsZero() || first.Before(out.first) {
			out.first = first
		}
		if last.After(out.last) {
			out.last = last
		}
	}
	if factsOnly {
		// User only: from the dashboard summary (dash_facts_hourly; the row count is exact, same as the report's count). The pattern summary counts
		// approximately on large sets (uniqCombined; 2.0.55 lab: "when did SA last log in?" 263,994, report 264,186). The last time is the hour end so that
		// the last hour of the hourly summary is included.
		rows, err := conn.Query(ctx, `SELECT toString(db_user), if(verb = '', toString(request_type), upper(toString(verb))), toUInt64(sum(events)), min(hour), max(hour)
			FROM dash_facts_hourly WHERE request_type IN ('DB_SQL','DB_ACCESS') AND hour >= ? AND hour < ? AND lower(toString(db_user)) IN ? GROUP BY 1, 2 SETTINGS max_execution_time = 60`, winFrom.UTC(), askEndOr(winEnd), users)
		if err != nil {
			return out, false
		}
		for rows.Next() {
			var u, v string
			var n uint64
			var f, l time.Time
			if err := rows.Scan(&u, &v, &n, &f, &l); err != nil {
				rows.Close()
				return out, false
			}
			add(u, v, n, f, l.Add(time.Hour))
		}
		rows.Close()
		if rows.Err() != nil || out.total == 0 {
			return out, false
		}
	} else if len(users) > 0 {
		rows, err := conn.Query(ctx, `SELECT e.entity, t.verb, toUInt64(e.events), e.first_seen, e.last_seen
			FROM (`+templateEntitiesView+`) AS e INNER JOIN (`+tplQ+`) AS t ON t.template_hash = e.template_hash
			WHERE e.entity_kind = 'user' AND lower(e.entity) IN ? SETTINGS max_execution_time = 60`, append(args, users)...)
		if err != nil {
			return out, false
		}
		for rows.Next() {
			var u, v string
			var n uint64
			var f, l time.Time
			if err := rows.Scan(&u, &v, &n, &f, &l); err != nil {
				rows.Close()
				return out, false
			}
			add(u, v, n, f, l)
		}
		rows.Close()
		if rows.Err() != nil {
			return out, false
		}
	} else {
		rows, err := conn.Query(ctx, tplQ+` SETTINGS max_execution_time = 60`, args...)
		if err != nil {
			return out, false
		}
		hashes := []uint64{}
		for rows.Next() {
			var h, n uint64
			var v string
			var f, l time.Time
			if err := rows.Scan(&h, &v, &n, &f, &l); err != nil {
				rows.Close()
				return out, false
			}
			add("", v, n, f, l)
			hashes = append(hashes, h)
		}
		rows.Close()
		if rows.Err() != nil {
			return out, false
		}
		if len(hashes) > 0 {
			urows, err := conn.Query(ctx, `SELECT entity, toUInt64(sum(events)) AS c FROM (`+templateEntitiesView+`)
				WHERE entity_kind = 'user' AND template_hash IN ? GROUP BY entity ORDER BY c DESC LIMIT 10 SETTINGS max_execution_time = 60`, hashes)
			if err == nil {
				for urows.Next() {
					var b askBucket
					if urows.Scan(&b.Key, &b.Count) == nil {
						perUser[b.Key] = b.Count
					}
				}
				urows.Close()
			}
		}
	}
	bucket := func(m map[string]uint64) []askBucket {
		b := make([]askBucket, 0, len(m))
		for k, v := range m {
			b = append(b, askBucket{Key: k, Count: v})
		}
		sort.Slice(b, func(i, j int) bool { return b[i].Count > b[j].Count || b[i].Count == b[j].Count && b[i].Key < b[j].Key })
		if len(b) > 10 {
			b = b[:10]
		}
		return b
	}
	out.byUser, out.byVerb = bucket(perUser), bucket(verbs)
	if !winFrom.IsZero() && out.total > 0 && out.first.Before(winFrom) {
		return out, false // the pattern has an event older than the window: the summary does not know the window's count
	}
	if guardOps && !s.digestCoversOps(ctx, opOnly, users, winFrom, out.total) {
		return out, false
	}
	return out, true
}

// digestCoversOps: is the digest total for an operation filter (digestTotal) exactly the same as the total of the same filter in the dashboard facts
// (dash_facts_hourly; every SQL event, text-less ones included). The filter condition of the digest (verb; sql_query empty) is applied to the facts rows.
// Unequal (digest incomplete: text-less events, partial fill, rows skipped on the second node; or approximate count: uniqCombined)
// or facts unreadable: false, the digest does not answer.
func (s *AssistantService) digestCoversOps(ctx context.Context, ops []askFilter, users []string, from time.Time, digestTotal uint64) bool {
	conds := []string{"request_type IN ('DB_SQL','DB_ACCESS')"}
	var args []any
	if !from.IsZero() {
		conds, args = append(conds, "hour >= ?"), append(args, from.UTC())
	}
	if len(users) > 0 {
		conds, args = append(conds, "lower(toString(db_user)) IN ?"), append(args, users)
	}
	var opConds []string
	var opArgs []any
	for _, f := range ops {
		if f.tplCond != "" {
			opConds, opArgs = append(opConds, f.tplCond), append(opArgs, f.tplArgs...)
			continue
		}
		opConds, opArgs = append(opConds, f.cond), append(opArgs, f.args...)
	}
	q := `SELECT toUInt64(sum(events)) FROM (SELECT upper(trimBoth(toString(verb))) AS verb, '' AS sql_query, events FROM dash_facts_hourly WHERE ` +
		strings.Join(conds, " AND ") + `) WHERE ` + strings.Join(opConds, " AND ") + ` SETTINGS max_execution_time = 30`
	var facts uint64
	if err := s.a.GM.Repo.Conn.QueryRow(ctx, q, append(args, opArgs...)...).Scan(&facts); err != nil {
		return false
	}
	return facts == digestTotal
}

// windowSource: filters + the given time window; if the window is beyond the hot tier the locked archive is included.
func (s *AssistantService) windowSource(ctx context.Context, plan askPlan, ignore map[string]bool, from, to time.Time) (string, []any, bool) {
	where := []string{"sql_timestamp >= ? AND sql_timestamp < ?"}
	if bc := askBaseCond(plan, ignore); bc != "" {
		where = append(where, bc)
	}
	args := []any{from.UTC(), to.UTC()}
	for _, f := range plan.Filters {
		if ignore[f.Key] || f.Key == "time" {
			continue
		}
		where, args = append(where, f.cond), append(args, f.args...)
	}
	src, archive := "global_db_activity_logs", false
	if s.a.GM.ColdSource != nil {
		if sub, ok := s.a.GM.ColdSource(ctx, from.UTC(), to.UTC()); ok {
			src, archive = "("+sub+") AS global_db_activity_logs", true
		}
	}
	return src + " WHERE " + strings.Join(where, " AND "), args, archive
}

func (s *AssistantService) listEvents(ctx context.Context, from string, args []any, limit int) ([]AskEvent, error) {
	rows, err := s.a.GM.Repo.Conn.Query(ctx, `SELECT sql_timestamp, db_user, client_ip, `+assetExpr+`, `+engineExpr+`, db_name, verb, request_type, substring(sql_query, 1, 1000)
		FROM `+from+` ORDER BY sql_timestamp DESC LIMIT `+strconv.Itoa(limit)+` SETTINGS max_execution_time = 120, do_not_merge_across_partitions_select_final = 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AskEvent{}
	for rows.Next() {
		var e AskEvent
		if err := rows.Scan(&e.Time, &e.User, &e.ClientIP, &e.Asset, &e.Engine, &e.Database, &e.Verb, &e.RequestType, &e.SQL); err != nil {
			return nil, err
		}
		e.Time = e.Time.UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// answerFromSummary: the total/first/last in the summary + events from the last and first activity day.
func (s *AssistantService) answerFromSummary(ctx context.Context, res askResult, sum askSummary, ignore map[string]bool, loc *time.Location, limit int, started time.Time) (askResult, error) {
	res.Summary = true
	res.Total, res.ByUser, res.ByVerb, res.Period = sum.total, sum.byUser, sum.byVerb, "day"
	switch res.GroupBy {
	case "user":
		res.ByGroup = sum.byUser
	case "operation":
		res.ByGroup = sum.byVerb
	}
	if sum.total > 0 {
		// The report runs in the first-last range the summary knows: all the matching events are there, the report does not scan the whole history.
		res.repFrom, res.repTo = sum.first.Add(-time.Second), sum.last.Add(2*time.Second)
		// The margin (-1 s / +2 s) does not exceed the question's time window: if there is a first activity hour at the window start (e.g. the day start 00:00 UTC in the "Shall I look further back?" confirmation)
		// the report started 1 s before the window; an event the count did not cover could appear in "Open in report". The end of an explicit range is
		// the same; the end of the default window is "now", the margin stays there (the last hour is rounded up to the hour end with the summary).
		for _, f := range res.Plan.Filters {
			if f.Key != "time" || ignore["time"] {
				continue
			}
			if !f.from.IsZero() && res.repFrom.Before(f.from) {
				res.repFrom = f.from
			}
			if !f.auto && !f.to.IsZero() && res.repTo.After(f.to) {
				res.repTo = f.to
			}
		}
		ctx2, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
		// Only the needed day is read depending on the answer form: "last" -> the last activity day, "first" -> the first activity day, the others both.
		// If the window is beyond the hot tier that day's archive files are read; the whole history is not scanned.
		readLast, readFirst := res.Intent != "first", res.Intent != "last"
		if readLast {
			end := sum.last.Add(time.Second) // the summary times may be rounded to the second (the event has milliseconds)
			start := sum.last.Add(-askSummaryWindow)
			if start.Before(sum.first) {
				start = sum.first
			}
			from, args, archive := s.windowSource(ctx2, res.Plan, ignore, start, end)
			ev, err := s.listEvents(ctx2, from, args, limit)
			if err != nil {
				return res, err
			}
			res.Events, res.Archive = ev, archive
			if readFirst && !start.After(sum.first) && len(ev) < limit && len(ev) > 0 {
				e := ev[len(ev)-1] // the window starts at the first event and all are in the list
				res.First, readFirst = &e, false
			}
		}
		if readFirst {
			ffrom, fargs, farch := s.windowSource(ctx2, res.Plan, ignore, sum.first, sum.first.Add(askSummaryWindow))
			if !readLast { // "first" question: the list is the events of the first activity day
				ev, err := s.listEvents(ctx2, ffrom, fargs, limit)
				if err != nil {
					return res, err
				}
				res.Events = ev
				if len(ev) > 0 && len(ev) < limit {
					e := ev[len(ev)-1]
					res.First = &e
				}
			}
			if res.First == nil {
				res.First = s.firstEvent(ctx2, ffrom, fargs)
			}
			res.Archive = res.Archive || farch
		}
		w := L(
			"Toplam ve ilk/son zaman analiz özetinden okundu (kilitli arşiv dahil, taramasız). Liste, son etkinlik gününün en yeni olaylarıdır; bütün olaylar için zaman aralığı yazın.",
			"Total and first/last time come from the analysis summary (archive included, no scan). The list shows the newest events of the last active day; give a time range for all events.")
		if !readLast {
			w = L(
				"Toplam ve ilk zaman analiz özetinden okundu (kilitli arşiv dahil, taramasız). Liste, ilk etkinlik gününün olaylarıdır; bütün olaylar için zaman aralığı yazın.",
				"Total and first time come from the analysis summary (archive included, no scan). The list shows the events of the first active day; give a time range for all events.")
		}
		res.Warning = &w
	}
	res.Answer = answerText(res, loc)
	res.TookMS = time.Since(started).Milliseconds()
	return res, nil
}

// summaryTop: a "most" question without filters (or with only a user) from the dashboard summaries (the whole history, archive included). There is no SQL-specific whole-history summary of program and
// server: ok=false, scan path.
//
// Window: from (default last 1 year, UTC day start) is filtered exactly with "hour >= from" in the hourly summary; in the daily object summary the row's
// first_ts must be in the window. If there is an object row that splits the boundary (if the day start differs in the server time zone) it falls back to the scan path.
func (s *AssistantService) summaryTop(ctx context.Context, res askResult, dim string, users []string, from time.Time, loc *time.Location, started time.Time) (askResult, bool) {
	// The table from dash_object_access, user/database/client/operation type from dash_facts_hourly (the whole history, SQL executions). The server
	// is on the scan path: dash_asset_hourly also counts policy violation rows. Until 2.0.37 the whole history was scanned ("most accessed tables" ~2 min on the lab; 15 ms with dash_object_access).
	var q string
	var args []any
	userCond := func(col string) string {
		if len(users) == 0 {
			return ""
		}
		args = append(args, users)
		return " AND lower(toString(" + col + ")) IN ?"
	}
	// The count is the execution count (execs = sum(event_count)): the same as the report's count mode (aggFastSource and the raw path). Until 2.0.52
	// database/client were counted by row count (events), user/program/operation type by the approximate pattern summary (uniqCombined): on the lab
	// "most client" said 17,208,317, the report 18,014,682. There is no whole-history summary of the program (dash_tuple_hourly is kept short): scan path.
	from = from.UTC()
	facts := func(expr, cond string) string {
		args = append(args, from)
		q := `SELECT ` + expr + ` AS k, toUInt64(sum(execs)) AS c FROM dash_facts_hourly WHERE request_type IN ('DB_SQL','DB_ACCESS') AND hour >= ?` + cond
		q += userCond("db_user")
		return q + ` GROUP BY k HAVING k != ''`
	}
	switch dim {
	case "user":
		q = facts(askGroupExprs["user"], "")
	case "operation":
		q = facts(askGroupExprs["operation"], "")
	case "object":
		args = append(args, from)
		q = `SELECT obj AS k, toUInt64(sum(events)) AS c FROM dash_object_access WHERE obj != '' AND first_ts >= ?`
		q += userCond("db_user")
		q += ` GROUP BY k`
		// A row that splits the window boundary (part of the day is outside the window): the summary cannot count exactly.
		var split uint64
		if err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count() FROM dash_object_access WHERE obj != '' AND first_ts < ? AND last_ts >= ? SETTINGS max_execution_time = 60`, from, from).Scan(&split); err != nil || split > 0 {
			return res, false
		}
	case "database":
		q = facts("toString(db_name)", " AND db_name != ''")
	case "client":
		q = facts("toString(client_ip)", " AND client_ip != ''")
	default:
		return res, false
	}
	conn := s.a.GM.Repo.Conn
	// An empty summary (the dashboard summary is not filled yet or there are only new rows) does not say "no events": scan path.
	if err := conn.QueryRow(ctx, `SELECT toUInt64(sum(c)) FROM (`+q+`) SETTINGS max_execution_time = 60`, args...).Scan(&res.Total); err != nil || res.Total == 0 {
		return res, false
	}
	rows, err := conn.Query(ctx, q+` ORDER BY c DESC, k LIMIT 10 SETTINGS max_execution_time = 60`, args...)
	if err != nil {
		return res, false
	}
	defer rows.Close()
	for rows.Next() {
		var b askBucket
		if err := rows.Scan(&b.Key, &b.Count); err != nil {
			return res, false
		}
		res.ByGroup = append(res.ByGroup, b)
	}
	if rows.Err() != nil {
		return res, false
	}
	var groups uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM (`+q+`) SETTINGS max_execution_time = 60`, args...).Scan(&groups); err == nil {
		res.GroupCount, res.GroupCountCapped = int(min(groups, askGroupCountCap)), groups > askGroupCountCap
	}
	if dim == "user" {
		res.ByUser = res.ByGroup
	}
	if dim == "operation" {
		res.ByVerb = res.ByGroup
	}
	res.Summary, res.Period = true, "day"
	w := L("Son 1 yıl (kilitli arşiv dahil) analiz özetinden sayıldı; yalnız SQL olayları. Başka bir aralık ya da daha eskisi için zaman yazın (ör. \"2024'te\").",
		"Counted over the last year (locked archive included) from the analysis summary; SQL events only. For another range or older data give a time (e.g. \"in 2024\").")
	res.Warning = &w
	res.Answer = answerText(res, loc)
	res.TookMS = time.Since(started).Milliseconds()
	return res, true
}

// topUsersOnly: if the plan (excluding removed ones) has only a user filter besides the default window or no filter at all, the
// users (lower case) and the window start, ok=true. If there is no default window (explicit time) ok=false: scan.
func topUsersOnly(plan askPlan, ignore map[string]bool) ([]string, time.Time, bool) {
	var users []string
	var from time.Time
	for _, f := range plan.Filters {
		if ignore[f.Key] {
			continue
		}
		if f.Key == "time" && f.auto {
			from = f.from
			continue
		}
		if f.Key != "user" || len(f.args) != 1 {
			return nil, from, false
		}
		u, ok := f.args[0].([]string)
		if !ok {
			return nil, from, false
		}
		users = u
	}
	return users, from, !from.IsZero()
}

// askEndOr: the end of the explicit window; if none a distant future (the default window goes up to today).
func askEndOr(end time.Time) time.Time {
	if end.IsZero() {
		return time.Now().UTC().Add(24 * time.Hour)
	}
	return end.UTC()
}

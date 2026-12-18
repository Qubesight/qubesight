// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The grouped view of the Security dashboard event list (SecurityEventsHandler, group=1): events identical except for time (same user, client,
// server, database, command, SQL, result, rule, program ...) in a single row, with how many times it occurred and its first-last time. All the times of a group are also
// read paged (gk=<group key>). Grouping is done on the server: a group is not split across pages. The source is the same condition as the plain list
// (count = event count; if the detection hits are older than the hot partition, the locked archive files of only the hit days are also read).

// secGroupCols: the fields that determine the group (the content of the event; excluding time, id, session and archive file).
const secGroupCols = `request_type, db_user, client_ip, server, db_name, verb, sqlq, error, rule_description, policy_name, severity, succeeded, source, prog, os_user`

// secGroupExprs: deriving the group fields from the raw row (the columns of the inner query).
const secGroupExprs = assetExpr + ` AS server, substring(sql_query, 1, 20000) AS sqlq, if(toString(source_program) != '', toString(source_program), toString(program)) AS prog`

// secEventsInner: the inner query that gives the events of the key without repetition, and its arguments; total: the event count.
func (gm *GuardiumManager) secEventsInner(ctx context.Context, key string, rg dashRange, includeSystem bool, user, ip, rule string) (string, []any, uint64, error) {
	conn := gm.Repo.Conn
	isPattern := false
	if d := secDetectorByKey(key); d != nil && d.Basis == "pattern" {
		isPattern = true
	}
	switch {
	case isPattern || key == "failed_logins" || key == "alert" || key == "brute_force":
		det := key
		if key == "failed_logins" || key == "brute_force" {
			det = "failed_login"
		}
		where, args := secHitsWhere(rg, det, includeSystem, user, ip, rule)
		if key == "brute_force" {
			burst, bargs := secBurstSet(rg, includeSystem)
			where += " AND " + secBurstKey("ts") + " IN (" + burst + ")"
			args = append(args, bargs...)
		}
		var total uint64
		var minTS, maxTS time.Time
		var days []uint32
		if err := conn.QueryRow(ctx, "SELECT count(), min(ts), max(ts), groupUniqArray(toYYYYMMDD(ts, 'UTC')) FROM dash_sec_hits WHERE "+where, args...).Scan(&total, &minTS, &maxTS, &days); err != nil {
			return "", nil, 0, err
		}
		if total == 0 {
			return "", nil, 0, nil
		}
		src := "global_db_activity_logs"
		if gm.ColdSource != nil {
			set := map[string]bool{}
			for _, d := range days {
				set[strconv.FormatUint(uint64(d), 10)] = true
			}
			pctx := context.WithValue(ctx, coldDaysKey{}, &coldPrune{coldDays: set, hotCond: dayRangesCond(set), hotDays: set})
			if sub, ok := gm.ColdSource(pctx, minTS.UTC(), maxTS.UTC().Add(time.Second)); ok {
				src = "(" + sub + ") AS global_db_activity_logs"
			}
		}
		inner := "SELECT * FROM " + src + " WHERE sql_timestamp >= ? AND sql_timestamp <= ? AND log_id IN (SELECT log_id FROM dash_sec_hits WHERE " + where +
			") ORDER BY sql_timestamp DESC LIMIT 1 BY log_id"
		return inner, append([]any{minTS, chSecondCeil(maxTS)}, args...), total, nil
	case key == "dos" || key == "data_leak":
		hot, hargs := secHotPairsSQL(key, rg, includeSystem)
		where := rg.tw("sql_timestamp") + " AND " + dashSQLTypes + " AND (db_user, toStartOfHour(sql_timestamp)) IN (SELECT db_user, hour FROM (" + hot + "))"
		args := append([]any{}, hargs...)
		if key == "data_leak" {
			where += " AND " + commandClassExpr() + " = 'SELECT'"
		}
		if user != "" {
			where += " AND db_user = ?"
			args = append(args, user)
		}
		var total uint64
		if err := conn.QueryRow(ctx, "SELECT uniqExact(log_id) FROM global_db_activity_logs WHERE "+where, args...).Scan(&total); err != nil {
			return "", nil, 0, err
		}
		return "SELECT * FROM global_db_activity_logs WHERE " + where + " ORDER BY sql_timestamp DESC LIMIT 1 BY log_id", args, total, nil
	}
	return "", nil, 0, errUnknownSecKey
}

var errUnknownSecKey = &errSecKey{}

type errSecKey struct{}

func (*errSecKey) Error() string { return "unknown key" }

// secGroupRow: a row of the grouped view (the event's fields + how many times, first/last time, group key).
type secGroupRow struct {
	secEventRow
	Group    string `json:"group_key"`
	Count    uint64 `json:"count"`
	First    string `json:"first_time"`
	Last     string `json:"last_time"`
	Sessions uint64 `json:"sessions"`
}

// secEventsGrouped: group=1 (groups, paged) and gk=<key> (the times of one group, paged).
func (gm *GuardiumManager) secEventsGrouped(w http.ResponseWriter, ctx context.Context, key string, rg dashRange, includeSystem bool, user, ip, rule, gk string, limit, offset int) {
	inner, args, total, err := gm.secEventsInner(ctx, key, rg, includeSystem, user, ip, rule)
	if err == errUnknownSecKey {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("bilinmeyen anahtar: "+key, "unknown key: "+key))
		return
	}
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar alınamadı: ", "events could not be retrieved: ", err))
		return
	}
	conn := gm.Repo.Conn
	base := "SELECT *, " + secGroupExprs + ", cityHash64(" + secGroupCols + ") AS gk FROM (" + inner + ")"
	if gk != "" {
		out := map[string]any{"total": uint64(0), "limit": limit, "offset": offset, "times": []string{}}
		if inner == "" {
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		n, err := strconv.ParseUint(gk, 10, 64)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz grup anahtarı", "invalid group key"))
			return
		}
		var count uint64
		if err := conn.QueryRow(ctx, "SELECT count() FROM ("+base+") WHERE gk = ?", append(append([]any{}, args...), n)...).Scan(&count); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("zamanlar alınamadı: ", "times could not be retrieved: ", err))
			return
		}
		rows, err := conn.Query(ctx, "SELECT formatDateTime(sql_timestamp, '%F %T') FROM ("+base+") WHERE gk = ? ORDER BY sql_timestamp DESC LIMIT "+strconv.Itoa(limit)+" OFFSET "+strconv.Itoa(offset),
			append(append([]any{}, args...), n)...)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("zamanlar alınamadı: ", "times could not be retrieved: ", err))
			return
		}
		defer rows.Close()
		times := []string{}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("zamanlar okunamadı: ", "times could not be read: ", err))
				return
			}
			times = append(times, s)
		}
		out["total"], out["times"] = count, times
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	groups := []secGroupRow{}
	var groupTotal uint64
	if inner != "" {
		q := "SELECT toString(gk), " + secGroupCols + `, count(), formatDateTime(min(sql_timestamp), '%F %T'), formatDateTime(max(sql_timestamp), '%F %T'),
			uniqExact(session_id), any(objects), any(source_file), any(session_id), toString(any(normalizedQueryHash(sql_query))), count() OVER ()
			FROM (` + base + `) GROUP BY gk, ` + secGroupCols + ` ORDER BY max(sql_timestamp) DESC, gk LIMIT ` + strconv.Itoa(limit) + " OFFSET " + strconv.Itoa(offset)
		rows, err := conn.Query(ctx, q, args...)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar alınamadı: ", "events could not be retrieved: ", err))
			return
		}
		defer rows.Close()
		for rows.Next() {
			var g secGroupRow
			e := &g.secEventRow
			if err := rows.Scan(&g.Group, &e.Type, &e.User, &e.IP, &e.Server, &e.DB, &e.Verb, &e.SQL, &e.Error, &e.Rule, &e.Policy, &e.Severity, &e.Succeeded, &e.Source, &e.Program, &e.OSUser,
				&g.Count, &g.First, &g.Last, &g.Sessions, &e.Objects, &e.File, &e.Session, &e.QueryHash, &groupTotal); err != nil {
				writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar okunamadı: ", "events could not be read: ", err))
				return
			}
			e.Time = g.Last
			groups = append(groups, g)
		}
		if err := rows.Err(); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar okunamadı: ", "events could not be read: ", err))
			return
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total": total, "groups_total": groupTotal, "limit": limit, "offset": offset, "groups": groups})
}

// secGroupedRequested: whether the request is for the grouped view or the group's times.
func secGroupedRequested(r *http.Request) (bool, string) {
	q := r.URL.Query()
	gk := strings.TrimSpace(q.Get("gk"))
	return q.Get("group") == "1" || gk != "", gk
}

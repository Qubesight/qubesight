// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

// The lists of the Access and Activity dashboard (Databases, DB Users, Accessed Objects, Client IPs, Most Frequent Errors, source system
// and devices, login attempts, session and query type cards) in full: the first 10 (8) are visible on the dashboard; "All" opens the whole window paged,
// searchable and downloadable as CSV. The queries are in the same scope as the lists in buildAuditDash (the same table, filter and count).

// dashListSpec: the name expression, count expression, table and window condition of the list.
type dashListSpec struct {
	name, count, table string
	where              func(rg dashRange) string
}

var dashListSpecs = map[string]dashListSpec{
	"dbs": {"db_name", "sum(events + folded)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashNotSelf + " AND " + dashKnown("db_name")
	}},
	"users": {"db_user", "sum(events + folded)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashNotSelf + " AND " + dashKnown("db_user")
	}},
	"objects": {"obj", "sum(cnt)", "dash_objects_daily", func(rg dashRange) string { return rg.dw() }},
	"clients": {db.ClientKeySQL("client_ip"), "sum(execs)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashSQLTypes
	}},
	// Most Frequent Errors (the first 160 characters of the error text; as on the dashboard).
	"errors": {"err", "sum(cnt)", "dash_errors_daily", func(rg dashRange) string { return rg.dw() }},
	// Source System Distribution: the source system (log_source) and Monitored Device / Sources (source).
	"log_sources": {"coalesce(nullIf(log_source,''),'Bilinmeyen')", "sum(events + folded)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashNotSelf
	}},
	"devices": {"coalesce(nullIf(source,''),'(yok)')", "sum(events + folded)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashNotSelf
	}},
	// Login Analysis: login attempts and failed logins per user (definition: login_failed.go).
	"logins": {"coalesce(nullIf(" + loginUserKey("db_user") + ", ''), '(bilinmeyen)')", "sum(events)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashLoginTypes
	}},
	// The "Successful logins" tile: the same filter as the tile (login attempt and not failed).
	"logins_ok": {"coalesce(nullIf(" + loginUserKey("db_user") + ", ''), '(bilinmeyen)')", "sum(events)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashLoginTypes + " AND NOT " + dashLoginFailed
	}},
	"failed_logins": {"coalesce(nullIf(" + loginUserKey("db_user") + ", ''), '(bilinmeyen)')", "sum(events)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashLoginFailed
	}},
	// Session card: unique sessions per user (approximate count, the same merge as the card). It also counts sessions whose card user is empty/"?"
	// (mostly failed logins): the list gives them in the "(unknown)" row, the totals match the card.
	"sessions": {dashSessionUserExpr(), "uniqCombined64Merge(sess)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashNotSelf
	}},
	// Query Type card: the event count per command (verb). The verb is converted to upper case (SELECT and select are a single row; the card counts the same as uniqExact(upper(verb))).
	// The UI's "See in report" matches the same definition as a case-insensitive exact match (InventoryActions.tsx verbs: ~(?i)^VERB$).
	"verbs": {"coalesce(nullIf(upper(verb),''),'(yok)')", "sum(events + folded)", "dash_facts_hourly", func(rg dashRange) string {
		return rg.fw() + " AND " + dashNotSelf
	}},
}

// dashSessionUserExpr: the user a session of the card belongs to. A session is the pair (session id, user): SQL Server reuses session ids (SPIDs) for different
// people, so the same id under two users is two sessions. The "Sessions" card and its list use this one key: the card is the sum of the per-user
// distinct counts, so the list always adds up to the card (lab 2.0.140 r9: card 36 distinct ids, list 69 = per user).
func dashSessionUserExpr() string {
	return "if(" + dashKnown("db_user") + ", db_user, '(bilinmeyen)')"
}

// dashSessionsTotalSQL: the "Sessions" card value for the window condition fw: the per-user distinct session counts added up (see dashSessionUserExpr).
func dashSessionsTotalSQL(fw string) string {
	return `SELECT coalesce(sum(c), 0) FROM (SELECT uniqCombined64Merge(sess) AS c FROM dash_facts_hourly WHERE ` + fw + ` GROUP BY ` + dashSessionUserExpr() + `)`
}

const dashListCSVMax = 100000

// DashListHandler: GET /api/v1/analytics/dash/list?list=<dashListSpecs key>&hours=|from=&to=&q=&limit=&offset=[&format=csv]
func (gm *GuardiumManager) DashListHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yalnız GET", "GET only"))
		return
	}
	qp := r.URL.Query()
	list := strings.TrimSpace(qp.Get("list"))
	spec, ok := dashListSpecs[list]
	if !ok {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("list=dbs|users|objects|clients|errors|log_sources|devices|logins|logins_ok|failed_logins|sessions|verbs zorunludur",
			"list=dbs|users|objects|clients|errors|log_sources|devices|logins|logins_ok|failed_logins|sessions|verbs is required"))
		return
	}
	if gm.Repo == nil || gm.Repo.Conn == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("ClickHouse bağlantısı yok", "no ClickHouse connection"))
		return
	}
	rg := parseDashRange(r)
	csvOut := qp.Get("format") == "csv"
	limit, _ := strconv.Atoi(qp.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset, _ := strconv.Atoi(qp.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	if csvOut {
		limit, offset = dashListCSVMax, 0
	}
	search := strings.TrimSpace(qp.Get("q"))
	if len(search) > 200 {
		search = search[:200]
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	// run: reads the list from one source (a table or a subquery).
	run := func(table, nameExpr, countExpr, where string) ([]dashNameCount, uint64, error) {
		var args []any
		if search != "" {
			where += " AND positionCaseInsensitiveUTF8(" + nameExpr + ", ?) > 0"
			args = append(args, search)
		}
		q := `SELECT n, c, count() OVER () AS total FROM (SELECT ` + nameExpr + ` AS n, ` + countExpr + ` AS c FROM ` + table + ` WHERE ` + where +
			` GROUP BY n) ORDER BY c DESC, n LIMIT ` + strconv.Itoa(limit) + ` OFFSET ` + strconv.Itoa(offset)
		rows, err := gm.Repo.Conn.Query(ctx, q, args...)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		items := []dashNameCount{}
		var total uint64
		for rows.Next() {
			var nc dashNameCount
			if err := rows.Scan(&nc.Name, &nc.Count, &total); err != nil {
				return nil, 0, err
			}
			items = append(items, nc)
		}
		return items, total, rows.Err()
	}
	var items []dashNameCount
	var total uint64
	var err error
	dayBased := list == "objects" || list == "errors" // lists read from the daily summary (a raw read is tried below)
	if raw, ok := dashRawListSQL(list, rg); ok && gm.dashListsExact(ctx, rg) {
		// If the window is short the list is read from the raw table with the window's own hour bounds (dash_window_lists.go); if empty it falls back to the daily summary.
		if it, tot, rerr := run(raw, "name", "sum(cnt)", "1 = 1"); rerr == nil && tot > 0 {
			items, total, dayBased = it, tot, false
		} else if rerr == nil && search != "" || rerr == nil && offset > 0 {
			// The search / page emptied the raw result but the list can be read raw: do not fall back to the summary (so the count base does not change).
			items, total, dayBased = it, tot, false
		}
	}
	if items == nil {
		items, total, err = run(spec.table, spec.name, spec.count, spec.where(rg))
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("liste okunamadı: ", "the list could not be read: ", err))
			return
		}
	}
	if csvOut {
		name := fmt.Sprintf("qubesight-%s-%s-%s.csv", list, rg.From.Format("20060102T15"), rg.To.Format("20060102T15"))
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		_, _ = w.Write([]byte("\xef\xbb\xbf")) // so that Excel recognises UTF-8
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"name", "events", "window_from_utc", "window_to_utc"})
		from, to := rg.From.Format(time.RFC3339), rg.To.Format(time.RFC3339)
		for _, it := range items { // names come from monitored systems: against formula injection
			_ = cw.Write([]string{csvFormulaSafe(it.Name), strconv.FormatUint(it.Count, 10), from, to})
		}
		cw.Flush()
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"list": list, "total": total, "items": items, "limit": limit, "offset": offset,
		"window_hours": rg.Hours, "custom": rg.Custom, "from": rg.From.Format(time.RFC3339), "to": rg.To.Format(time.RFC3339),
		"day_based": dayBased, // true: the numbers are whole UTC days (the window's edge days as a whole)
	})
}

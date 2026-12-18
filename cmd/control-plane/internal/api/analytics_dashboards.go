// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/qubesight/control-plane/internal/db"
)

// Security / Optimization / Audit dashboards: a single endpoint, JSON by window
// (24/168/720/0=all or a custom range). The data is read from the pre-computed tables; the result is kept in memory
// as long as the pre-computation checkpoint does not change.

type dashCacheEntry struct {
	body      []byte
	createdAt time.Time
}

var (
	dashCacheMu    sync.Mutex
	dashCacheStore = map[string]dashCacheEntry{}
)

func dashCacheGet(key string) ([]byte, bool) {
	dashCacheMu.Lock()
	defer dashCacheMu.Unlock()
	e, ok := dashCacheStore[key]
	if !ok || time.Since(e.createdAt) > 12*time.Hour {
		return nil, false
	}
	return e.body, true
}

func dashCacheSet(key string, body []byte) {
	dashCacheMu.Lock()
	defer dashCacheMu.Unlock()
	if len(dashCacheStore) > 400 {
		dashCacheStore = map[string]dashCacheEntry{}
	}
	dashCacheStore[key] = dashCacheEntry{body: body, createdAt: time.Now()}
}

// dashRange is the hour-aligned time range of a dashboard request. hours=24/168/720/0(all) or a custom range
// with from/to (ISO 8601, UTC if there is no time zone) is given; the default is the last 24 hours.
type dashRange struct {
	From, To time.Time // hour-aligned; To exclusive
	Custom   bool
	Hours    int
	Key      string
	// Zone: the display time zone in Settings; the day and day x hour breakdowns are computed in this zone (UTC if empty).
	Zone string
}

// zone is the time zone name that will go into the query text; only a value from the supported list is accepted (it is embedded in the text).
func (rg dashRange) zone() string {
	if supportedDisplayTimeZones[rg.Zone] {
		return rg.Zone
	}
	return "UTC"
}

func parseDashTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func parseDashRange(r *http.Request) dashRange {
	q := r.URL.Query()
	now := time.Now().UTC()
	if f, ok := parseDashTime(q.Get("from")); ok {
		to, ok2 := parseDashTime(q.Get("to"))
		if !ok2 {
			to = now
		}
		if to.Before(f) {
			f, to = to, f
		}
		// A custom range has no age or length limit (2.0.141); only the ClickHouse DateTime floor (1970-01-01) bounds the start.
		if f.Before(time.Unix(0, 0).UTC()) {
			f = time.Unix(0, 0).UTC()
		}
		from := f.Truncate(time.Hour)
		toEnd := to.Truncate(time.Hour)
		if toEnd.Before(to) {
			toEnd = toEnd.Add(time.Hour)
		}
		if !toEnd.After(from) {
			toEnd = from.Add(time.Hour)
		}
		return dashRange{From: from, To: toEnd, Custom: true, Key: from.Format("20060102T15") + "-" + toEnd.Format("20060102T15")}
	}
	hours := 24
	switch strings.TrimSpace(q.Get("hours")) {
	case "168":
		hours = 168
	case "720":
		hours = 720
	case "8760", "1y", "0", "all":
		// "Last 1 year" is the largest ready window; all-time (0/all) was removed in 2.0.98, old links count as 1 year.
		hours = db.MaxWindowHours
	}
	to := now.Truncate(time.Hour).Add(time.Hour)
	from := time.Unix(0, 0).UTC()
	if hours > 0 {
		from = now.Add(-time.Duration(hours) * time.Hour).Truncate(time.Hour)
	}
	return dashRange{From: from, To: to, Hours: hours, Key: fmt.Sprintf("h%d", hours)}
}

// fw: the hourly summary table condition; tw: timestamped tables; dw: daily tables.
func (rg dashRange) fw() string {
	return fmt.Sprintf("hour >= toDateTime('%s', 'UTC') AND hour < toDateTime('%s', 'UTC')", rg.From.Format("2006-01-02 15:04:05"), rg.To.Format("2006-01-02 15:04:05"))
}
func (rg dashRange) tw(col string) string {
	return fmt.Sprintf("%s >= toDateTime('%s', 'UTC') AND %s < toDateTime('%s', 'UTC')", col, rg.From.Format("2006-01-02 15:04:05"), col, rg.To.Format("2006-01-02 15:04:05"))
}
func (rg dashRange) dw() string {
	return fmt.Sprintf("day >= toDate('%s') AND day <= toDate('%s')", rg.From.Format("2006-01-02"), rg.To.Add(-time.Second).Format("2006-01-02"))
}

const (
	dashSQLTypes = "request_type IN ('DB_SQL','DB_ACCESS')"
	dashNotSelf  = "request_type NOT LIKE 'GUARDIUM_%'"
)

// AnalyticsDashboardHandler handles GET /api/v1/analytics/dash?type=&hours=|from=&to=
func (gm *GuardiumManager) AnalyticsDashboardHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	dashType := strings.TrimSpace(r.URL.Query().Get("type"))
	if dashType != "security" && dashType != "optimization" && dashType != "audit" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("type=security|optimization|audit zorunludur", "type=security|optimization|audit is required"))
		return
	}
	rg := parseDashRange(r)
	includeSystem := r.URL.Query().Get("include_system") == "1"
	// The day and day x hour breakdowns are in the display time zone; if the setting cannot be read, the default zone.
	if zone, err := gm.displayTimeZone(r.Context()); err == nil && supportedDisplayTimeZones[zone] {
		rg.Zone = zone
	} else {
		rg.Zone = defaultDisplayTimeZone
	}

	// If the pre-computation tables are not ready (first start) the response is given with the current status information.
	st := currentDashStatus()
	// The key contains the processed data state (checkpoint): as long as no new data arrives, the same result returns instantly.
	// In relative windows (24h/7d/30d) the window slides when the hour changes, so the hour is also part of the key.
	hourKey := ""
	if rg.Hours > 0 {
		hourKey = time.Now().UTC().Format("2006010215")
	}
	cacheKey := fmt.Sprintf("dash:%s:%s:%t:%d:%s:%s", dashType, rg.Key, includeSystem, st.Watermark, hourKey, rg.zone())
	if body, ok := dashCacheGet(cacheKey); ok {
		w.Header().Set("X-Dash-Cache", "HIT")
		w.Write(body)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	// The behaviour detectors classify commands with joinGet() on the sentence lookup tables (see dashRefresh).
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Guardium eşleme tabloları hazırlanamadı: ", "Guardium mapping tables could not be prepared: ", err))
		return
	}

	var payload map[string]interface{}
	var err error
	switch dashType {
	case "security":
		payload, err = gm.buildSecurityDash(ctx, rg, includeSystem)
	case "optimization":
		payload, err = gm.buildOptimizationDash(ctx, rg)
	default:
		payload, err = gm.buildAuditDash(ctx, rg)
	}
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("dashboard verisi alınamadı: ", "dashboard data could not be retrieved: ", err))
		return
	}
	payload["window_hours"] = rg.Hours
	payload["custom"] = rg.Custom
	payload["from"] = rg.From.Format(time.RFC3339)
	payload["to"] = rg.To.Format(time.RFC3339)
	payload["rollup"] = map[string]interface{}{
		"ready": st.Ready, "as_of": time.UnixMilli(st.Watermark).UTC().Format(time.RFC3339), "lag_ms": st.Lag, "error": st.Err,
		"reconcile": currentDashReconcileStatus().apiMap(),
	}
	body, _ := json.Marshal(payload)
	// A dashboard one section of which could not be read (a query, row or stream error; e.g. memory limit, the 60 s time limit) is not written to the cache: the key changes only
	// with the watermark or the hour, and a missing/empty dashboard would be served for hours.
	if partial, _ := payload["partial"].(bool); st.Ready && !partial {
		dashCacheSet(cacheKey, body)
	}
	w.Write(body)
}

// ---------- common read helpers ----------

type dashNameCount struct {
	Name  string `json:"name"`
	Count uint64 `json:"count"`
}

func (gm *GuardiumManager) dashNameCounts(ctx context.Context, p *dashPar, what, q string, args ...any) []dashNameCount {
	out := []dashNameCount{}
	rows, err := gm.Repo.Conn.Query(ctx, q, args...)
	if err != nil {
		p.note(what, err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var nc dashNameCount
		if err := rows.Scan(&nc.Name, &nc.Count); err != nil {
			p.note(what, err)
			continue
		}
		out = append(out, nc)
	}
	p.note(what, rows.Err())
	return out
}

// dashPar: runs independent pre-computation queries concurrently (each task writes only to its own variable). The read errors of the sections
// (query, row, stream cut midway - once the chmem memory attempts are finished the error shows only through Err) are collected: the dashboard is marked "incomplete".
type dashPar struct {
	wg   sync.WaitGroup
	mu   sync.Mutex
	errs []string
}

func (p *dashPar) do(f func()) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		f()
	}()
}

// note records a section's read error (nil is ignored).
func (p *dashPar) note(what string, err error) {
	if err == nil {
		return
	}
	log.Printf("[dashboard] could not read %s: %v", what, err)
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.errs) < 10 {
		p.errs = append(p.errs, what+": "+trunc(err.Error(), 300))
	}
}

// mark marks the payload incomplete if there was an error (the handler does not write an incomplete payload to the cache; the UI can show a warning).
func (p *dashPar) mark(payload map[string]interface{}) map[string]interface{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.errs) > 0 {
		payload["partial"] = true
		payload["partial_errors"] = append([]string(nil), p.errs...)
	}
	return payload
}

const dashFailedSet = "('0','FALSE','false')"

// dashKnown: the values Guardium writes in place of empty ("?", "N/A" ...; see ignorePlaceholders) are not counted as user/database.
func dashKnown(col string) string {
	return "lower(" + col + ") NOT IN ('', '?', 'n/a', 'na', 'null', 'none', 'unknown')"
}

// ---------- AUDIT ----------

func (gm *GuardiumManager) buildAuditDash(ctx context.Context, rg dashRange) (map[string]interface{}, error) {
	fw := rg.fw() + " AND " + dashNotSelf
	sqlFw := rg.fw() + " AND " + dashSQLTypes
	conn := gm.Repo.Conn
	var p dashPar

	var total, dbs, users, sources, verbs, sessions uint64
	var sumErr error
	p.do(func() {
		sumErr = conn.QueryRow(ctx, `SELECT coalesce(sum(events + folded),0), uniqExactIf(db_name, `+dashKnown("db_name")+`), uniqExactIf(db_user, `+dashKnown("db_user")+`), uniqExact(source), uniqExact(upper(verb))
			FROM dash_facts_hourly WHERE `+fw).Scan(&total, &dbs, &users, &sources, &verbs)
	})
	p.do(func() {
		p.note("oturum sayısı", conn.QueryRow(ctx, dashSessionsTotalSQL(fw)).Scan(&sessions))
	})

	// SQL events by command class (execution count), other event types as separate rows.
	// A row with an empty class (no verb and no query text) is not a command: it is an access record without a command (MSSQL/MySQL/PostgreSQL access rows), not "Other".
	classLabel := map[string]string{
		"SELECT": "DQL (Sorgu/Okuma)", "DML": "DML (Veri Yazma)", "DDL": "DDL (Şema)", "DCL": "DCL (Yetki)",
		"TCL": "TCL (İşlem)", "EXEC": "EXEC (Yordam)", "SESSION": "SESSION (Oturum/Ortam)", "PROC": "PROC (Akış/Blok)",
		"ADMIN": "ADMIN (Yönetim/İzleme)", "OTHER": "Diğer / Native", "": "Erişim (komut metni yok)",
	}
	// Guardium login failure exceptions with no pair are of type 'LOGIN_FAILED' in the summary (login_failed.go); in the distribution they are still an exception.
	extra := map[string]string{"SESSION_CONNECT": "Oturum Bağlantısı", "EXCEPTION": "Hata / İstisna", dashLoginFailedType: "Hata / İstisna", "POLICY_VIOLATION": "Politika İhlali"}
	// Key: the fixed id of the class (the UI slice links to the relevant report): SELECT | DML | DDL | DCL | TCL | EXEC | SESSION | PROC | ADMIN | OTHER |
	// NONE (no command text) | LOGIN (session connection) | ERROR | VIOLATION.
	type classCount struct {
		Class string `json:"class"`
		Key   string `json:"key"`
		Count uint64 `json:"count"`
	}
	extraKey := map[string]string{"SESSION_CONNECT": "LOGIN", "EXCEPTION": "ERROR", dashLoginFailedType: "ERROR", "POLICY_VIOLATION": "VIOLATION"}
	classes := []classCount{}
	p.do(func() {
		merged := map[string]uint64{}
		keys := map[string]string{}
		if cr, err := conn.Query(ctx, `SELECT request_type, cls, sum(execs) FROM dash_facts_hourly WHERE `+fw+` GROUP BY request_type, cls`); err == nil {
			for cr.Next() {
				var rt, cls string
				var c uint64
				if err := cr.Scan(&rt, &cls, &c); err != nil {
					p.note("komut sınıfları", err)
					continue
				}
				label, key := "Diğer / Native", "OTHER"
				if l, ok := extra[rt]; ok {
					label, key = l, extraKey[rt]
				} else if rt == "DB_SQL" || rt == "DB_ACCESS" {
					if l, ok := classLabel[cls]; ok {
						label, key = l, cls
					}
					if cls == "" {
						key = "NONE"
					}
				}
				merged[label] += c
				keys[label] = key
			}
			p.note("komut sınıfları", cr.Err())
			cr.Close()
		} else {
			p.note("komut sınıfları", err)
		}
		for l, c := range merged {
			classes = append(classes, classCount{l, keys[l], c})
		}
		sort.Slice(classes, func(i, j int) bool { return classes[i].Count > classes[j].Count })
	})

	// Login attempts: login rows and Guardium login failure exceptions with no pair (definition: login_failed.go).
	var loginOK, loginFail uint64
	p.do(func() {
		p.note("giriş sayıları", conn.QueryRow(ctx, `SELECT sumIf(events, NOT `+dashLoginFailed+`), sumIf(events, `+dashLoginFailed+`)
			FROM dash_facts_hourly WHERE `+rg.fw()+` AND `+dashLoginTypes).Scan(&loginOK, &loginFail))
	})

	type dayPoint struct {
		Day   string `json:"day"`
		Count uint64 `json:"count"`
	}
	daily := []dayPoint{}
	p.do(func() {
		if dr, err := conn.Query(ctx, `SELECT formatDateTime(toDate(hour, '`+rg.zone()+`'), '%Y-%m-%d') AS d, sum(execs) FROM dash_facts_hourly WHERE `+sqlFw+` GROUP BY d ORDER BY d`); err == nil {
			for dr.Next() {
				var pt dayPoint
				if err := dr.Scan(&pt.Day, &pt.Count); err != nil {
					p.note("günlük hacim", err)
					continue
				}
				daily = append(daily, pt)
			}
			p.note("günlük hacim", dr.Err())
			dr.Close()
		} else {
			p.note("günlük hacim", err)
		}
	})

	// Logins and failed logins per user: the empty and "?" user (Guardium placeholder) are collected in the "(unknown)" row.
	var dayLists atomic.Bool // the error/object lists were read from the daily summary (whole UTC days)
	var loginsByUser, failedLoginsByUser, bySource, byDevice, topDBs, topUsers, topObjects, topClients, topErrors []dashNameCount
	p.do(func() {
		loginsByUser = gm.dashNameCounts(ctx, &p, "liste", `SELECT coalesce(nullIf(`+loginUserKey("db_user")+`, ''), '(bilinmeyen)') u, sum(events) c FROM dash_facts_hourly
			WHERE `+rg.fw()+` AND `+dashLoginTypes+` GROUP BY u ORDER BY c DESC, u LIMIT 10`)
	})
	p.do(func() {
		failedLoginsByUser = gm.dashNameCounts(ctx, &p, "liste", `SELECT coalesce(nullIf(`+loginUserKey("db_user")+`, ''), '(bilinmeyen)') u, sum(events) c FROM dash_facts_hourly
			WHERE `+rg.fw()+` AND `+dashLoginFailed+` GROUP BY u ORDER BY c DESC, u LIMIT 10`)
	})
	p.do(func() {
		bySource = gm.dashNameCounts(ctx, &p, "liste", `SELECT coalesce(nullIf(log_source,''),'Bilinmeyen'), sum(events + folded) c FROM dash_facts_hourly WHERE `+fw+` GROUP BY 1 ORDER BY c DESC, 1 LIMIT 10`)
	})
	p.do(func() {
		byDevice = gm.dashNameCounts(ctx, &p, "liste", `SELECT coalesce(nullIf(source,''),'(yok)'), sum(events + folded) c FROM dash_facts_hourly WHERE `+fw+` GROUP BY 1 ORDER BY c DESC, 1 LIMIT 10`)
	})
	// The database and user lists are in the same scope as the summary cards (in addition to SQL, session, error and violation events; by event count):
	// if only databases that run SQL are listed under the "Monitored DB 2" card, the card and the list contradict each other.
	p.do(func() {
		topDBs = gm.dashNameCounts(ctx, &p, "liste", `SELECT db_name, sum(events + folded) c FROM dash_facts_hourly WHERE `+fw+` AND `+dashKnown("db_name")+` GROUP BY db_name ORDER BY c DESC, db_name LIMIT 10`)
	})
	p.do(func() {
		topUsers = gm.dashNameCounts(ctx, &p, "liste", `SELECT db_user, sum(events + folded) c FROM dash_facts_hourly WHERE `+fw+` AND `+dashKnown("db_user")+` GROUP BY db_user ORDER BY c DESC, db_user LIMIT 10`)
	})
	p.do(func() {
		topObjects = gm.dashTopList(ctx, &p, "objects", rg, 10, &dayLists)
	})
	p.do(func() {
		topClients = gm.dashNameCounts(ctx, &p, "liste", `SELECT `+db.ClientKeySQL("client_ip")+` k, sum(execs) c FROM dash_facts_hourly WHERE `+sqlFw+` GROUP BY k ORDER BY c DESC, k LIMIT 10`)
	})
	p.do(func() {
		topErrors = gm.dashTopList(ctx, &p, "errors", rg, 8, &dayLists)
	})
	p.wg.Wait()
	if sumErr != nil {
		return nil, sumErr
	}

	return p.mark(map[string]interface{}{
		"summary": map[string]interface{}{
			"total_events": total, "active_dbs": dbs, "active_users": users, "sources": sources, "sessions": sessions, "query_types": verbs,
		},
		"sql_classes": classes, "logins_ok": loginOK, "logins_failed": loginFail, "logins_by_user": loginsByUser,
		"failed_logins_by_user": failedLoginsByUser, "by_source": bySource, "by_device": byDevice, "top_dbs": topDBs, "top_users": topUsers, "top_objects": topObjects,
		"top_clients": topClients, "daily": daily, "top_errors": topErrors, "day_lists": dayLists.Load(),
	}), nil
}

// ---------- OPTIMIZATION ----------

// perfVerbKey: the command key of the Performance dashboard (Command Distribution, activity dictionary). Sources may write the verb with different case
// (SELECT / select): it is converted to upper case and counted in a single row. The UI's "See in report" filters case-insensitively with the same definition
// (perfDrill.ts verbReport: ~(?i)^VERB$).
const perfVerbKey = "coalesce(nullIf(upper(verb),''),'Diğer')"

func (gm *GuardiumManager) buildOptimizationDash(ctx context.Context, rg dashRange) (map[string]interface{}, error) {
	sqlFw := rg.fw() + " AND " + dashSQLTypes
	conn := gm.Repo.Conn
	var p dashPar

	var rtN, b1, b2, b3, b4, b5, b6 uint64
	var rtSum, rtMax float64
	var q []float64
	p.do(func() {
		p.note("yanıt süreleri", conn.QueryRow(ctx, `SELECT sum(rt_n), sum(rt_sum), max(rt_max), sum(b1), sum(b2), sum(b3), sum(b4), sum(b5), sum(b6),
			quantilesTDigestMerge(0.5, 0.95, 0.99)(rt_q) FROM dash_facts_hourly WHERE `+sqlFw).Scan(&rtN, &rtSum, &rtMax, &b1, &b2, &b3, &b4, &b5, &b6, &q))
	})

	// Slowest queries: from the daily pre-computed ids, the detail from the raw table.
	// Detail (when the row is clicked): who, when, from where, on which server/database; the source of the duration (rt_source):
	//   archive_sql: the full SQL record of the Guardium archive (GDM_CONSTRUCT_TEXT.RESPONSE_TIME, the request -> response time measured by S-TAP, ms);
	//   archive_avg: an access record without full SQL (GDM_CONSTRUCT_INSTANCE.AVG_EXECUTION_TIME, the average of the executions in the slice, ms);
	//   reported: the response time the source itself reported (ms).
	type slowQuery struct {
		Time       string  `json:"time"`
		User       string  `json:"user"`
		DB         string  `json:"db"`
		IP         string  `json:"ip"`
		RT         float64 `json:"rt_ms"`
		SQL        string  `json:"sql"`
		Verb       string  `json:"verb"`
		Server     string  `json:"server"`
		Program    string  `json:"program"`
		OSUser     string  `json:"os_user"`
		Session    string  `json:"session_id"`
		Type       string  `json:"request_type"`
		Succeeded  string  `json:"succeeded"`
		Records    string  `json:"records_affected"`
		Returned   string  `json:"returned_data_count"`
		Executions uint32  `json:"event_count"`
		Source     string  `json:"source"`
		File       string  `json:"source_file"`
		RTRaw      string  `json:"response_time"`
		RTSource   string  `json:"rt_source"`
	}
	slow := []slowQuery{}
	p.do(func() {
		var ids []uuid.UUID
		var slowTimes []time.Time
		rtByID := map[uuid.UUID]float64{}
		posByID := map[uuid.UUID]int{} // place in the (deterministic) dash_slow order: the tie-break for equal response times below
		var slowPos []int
		var minTS, maxTS time.Time
		if sr, err := conn.Query(ctx, `SELECT log_id, rt, ts FROM dash_slow WHERE `+rg.dw()+` AND `+rg.tw("ts")+` ORDER BY rt DESC, ts DESC, log_id LIMIT 15`); err == nil {
			for sr.Next() {
				var id uuid.UUID
				var rt float64
				var ts time.Time
				if err := sr.Scan(&id, &rt, &ts); err != nil {
					p.note("en yavaş sorgular", err)
					continue
				}
				ids, slowTimes = append(ids, id), append(slowTimes, ts)
				rtByID[id] = rt
				posByID[id] = len(ids) - 1
				if minTS.IsZero() || ts.Before(minTS) {
					minTS = ts
				}
				if ts.After(maxTS) {
					maxTS = ts
				}
			}
			p.note("en yavaş sorgular", sr.Err())
			sr.Close()
		} else {
			p.note("en yavaş sorgular", err)
		}
		if len(ids) == 0 {
			return
		}
		// If the events are older than the hot partition, the locked archive files of only those days are also read (the same path as the security dashboard's samples).
		src := "global_db_activity_logs"
		if gm.ColdSource != nil {
			days := map[string]bool{}
			for _, t := range slowTimes {
				days[t.UTC().Format("20060102")] = true
			}
			pctx := context.WithValue(ctx, coldDaysKey{}, &coldPrune{coldDays: days, hotCond: dayRangesCond(days), hotDays: days})
			if sub, ok := gm.ColdSource(pctx, minTS.UTC(), maxTS.UTC().Add(time.Second)); ok {
				src = "(" + sub + ") AS global_db_activity_logs"
			}
		}
		if dr, err := conn.Query(ctx, `SELECT log_id, formatDateTime(sql_timestamp, '%F %T'), db_user, db_name, client_ip, substring(sql_query, 1, 20000), verb,
			`+assetExpr+`, if(toString(source_program) != '', toString(source_program), toString(program)), os_user, session_id, request_type, succeeded,
			records_affected, returned_data_count, event_count, source, source_file, response_time,
			multiIf(startsWith(source, 'restore:') AND request_type = 'DB_ACCESS', 'archive_avg', startsWith(source, 'restore:'), 'archive_sql', 'reported')
			FROM `+src+` WHERE sql_timestamp >= ? AND sql_timestamp <= ? AND log_id IN (?) ORDER BY sql_timestamp DESC LIMIT 1 BY log_id`, minTS, chSecondCeil(maxTS), ids); err == nil {
			for dr.Next() {
				var id uuid.UUID
				var sq slowQuery
				if err := dr.Scan(&id, &sq.Time, &sq.User, &sq.DB, &sq.IP, &sq.SQL, &sq.Verb, &sq.Server, &sq.Program, &sq.OSUser, &sq.Session, &sq.Type, &sq.Succeeded,
					&sq.Records, &sq.Returned, &sq.Executions, &sq.Source, &sq.File, &sq.RTRaw, &sq.RTSource); err != nil {
					p.note("en yavaş sorgu ayrıntısı", err)
					continue
				}
				sq.RT = rtByID[id]
				slow, slowPos = append(slow, sq), append(slowPos, posByID[id])
			}
			p.note("en yavaş sorgu ayrıntısı", dr.Err())
			dr.Close()
		} else {
			p.note("en yavaş sorgu ayrıntısı", err)
		}
		// Equal response times keep the order of the id list; the detail query returns its rows in no fixed order (24.3 and 26.8 differ).
		idx := make([]int, len(slow))
		for i := range idx {
			idx[i] = i
		}
		sort.Slice(idx, func(i, j int) bool {
			a, b := idx[i], idx[j]
			if slow[a].RT != slow[b].RT {
				return slow[a].RT > slow[b].RT
			}
			return slowPos[a] < slowPos[b]
		})
		sorted := make([]slowQuery, len(slow))
		for i, k := range idx {
			sorted[i] = slow[k]
		}
		slow = sorted
	})

	pairs := []map[string]interface{}{}
	p.do(func() {
		if pr, err := conn.Query(ctx, `SELECT db_user, `+perfVerbKey+` AS v, sum(execs) c FROM dash_facts_hourly WHERE `+sqlFw+` AND db_user != '' GROUP BY db_user, v ORDER BY c DESC, db_user, v LIMIT 12`); err == nil {
			for pr.Next() {
				var u, v string
				var c uint64
				if err := pr.Scan(&u, &v, &c); err != nil {
					p.note("kullanıcı etkinlikleri", err)
					continue
				}
				pairs = append(pairs, map[string]interface{}{"user": u, "verb": v, "count": c})
			}
			p.note("kullanıcı etkinlikleri", pr.Err())
			pr.Close()
		} else {
			p.note("kullanıcı etkinlikleri", err)
		}
	})

	type hourPoint struct {
		Hour   string `json:"hour"`
		Count  uint64 `json:"count"`
		Errors uint64 `json:"errors"`
	}
	hourly := []hourPoint{}
	p.do(func() {
		if hr, err := conn.Query(ctx, `SELECT formatDateTime(hour, '%Y-%m-%d %H:00') AS h, sum(execs), sumIf(events + folded, succeeded IN `+dashFailedSet+`)
			FROM dash_facts_hourly WHERE `+sqlFw+` GROUP BY hour ORDER BY hour`); err == nil {
			for hr.Next() {
				var pt hourPoint
				if err := hr.Scan(&pt.Hour, &pt.Count, &pt.Errors); err != nil {
					p.note("saatlik hacim", err)
					continue
				}
				hourly = append(hourly, pt)
			}
			p.note("saatlik hacim", hr.Err())
			hr.Close()
		} else {
			p.note("saatlik hacim", err)
		}
	})
	type heatCell struct {
		Dow   uint8  `json:"dow"`
		Hour  uint8  `json:"hour"`
		Count uint64 `json:"count"`
	}
	heat := []heatCell{}
	p.do(func() {
		// The day x hour grid is in the display time zone (with UTC hours, midnight in Turkey would appear as 21:00).
		lt := `toTimeZone(hour, '` + rg.zone() + `')`
		if hh, err := conn.Query(ctx, `SELECT toDayOfWeek(`+lt+`), toHour(`+lt+`), sum(execs) FROM dash_facts_hourly WHERE `+sqlFw+` GROUP BY 1, 2`); err == nil {
			for hh.Next() {
				var c heatCell
				if err := hh.Scan(&c.Dow, &c.Hour, &c.Count); err != nil {
					p.note("gün × saat ısı haritası", err)
					continue
				}
				heat = append(heat, c)
			}
			p.note("gün × saat ısı haritası", hh.Err())
			hh.Close()
		} else {
			p.note("gün × saat ısı haritası", err)
		}
	})

	var verbs, topUsers, topDBs, topObjects []dashNameCount
	var dayLists atomic.Bool // the object list was read from the daily summary (whole UTC days)
	p.do(func() {
		verbs = gm.dashNameCounts(ctx, &p, "liste", `SELECT `+perfVerbKey+` AS v, sum(execs) c FROM dash_facts_hourly WHERE `+sqlFw+` GROUP BY v ORDER BY c DESC, v LIMIT 12`)
	})
	p.do(func() {
		topUsers = gm.dashNameCounts(ctx, &p, "liste", `SELECT db_user, sum(execs) c FROM dash_facts_hourly WHERE `+sqlFw+` AND db_user != '' GROUP BY db_user ORDER BY c DESC, db_user LIMIT 10`)
	})
	p.do(func() {
		topDBs = gm.dashNameCounts(ctx, &p, "liste", `SELECT coalesce(nullIf(db_name,''),'(yok)') AS d, sum(execs) c FROM dash_facts_hourly WHERE `+sqlFw+` GROUP BY d ORDER BY c DESC, d LIMIT 10`)
	})
	p.do(func() {
		topObjects = gm.dashTopList(ctx, &p, "objects", rg, 10, &dayLists)
	})
	p.wg.Wait()

	var avg, p95, p99 float64
	if rtN > 0 {
		avg = rtSum / float64(rtN)
	}
	if len(q) == 3 && rtN > 0 {
		p95, p99 = q[1], q[2]
	}
	return p.mark(map[string]interface{}{
		"rt": map[string]interface{}{"avg_ms": avg, "p95_ms": p95, "p99_ms": p99, "max_ms": rtMax, "measured": rtN},
		"rt_buckets": []map[string]interface{}{
			{"label": "< 10 ms", "count": b1}, {"label": "10-100 ms", "count": b2}, {"label": "100 ms - 1 sn", "count": b3},
			{"label": "1-10 sn", "count": b4}, {"label": "10 sn - 1 dk", "count": b5}, {"label": "> 1 dk", "count": b6},
		},
		"slowest_queries": slow, "verbs": verbs, "top_users": topUsers, "top_dbs": topDBs, "top_objects": topObjects,
		"user_activities": pairs, "hourly": hourly, "heat": heat, "day_lists": dayLists.Load(),
	}), nil
}

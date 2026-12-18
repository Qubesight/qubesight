// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

// Home page (Monitoring -> Overview) security posture and SQL command breakdown.
//
// Previously these two cards were computed from only the last 50 events (GetThreats) but presented as the overall state. They now come from the real
// totals of the selected window, from the pre-aggregated tables (the raw table is not scanned):
//
//	dash_facts_hourly  DB_SQL events and command class (SELECT/DML/DDL/DCL/TCL/EXEC/SESSION/PROC/ADMIN) in the window; Guardium policy alerts
//	dash_sec_hits      event IDs of the pattern detections (SQL injection, data/schema tampering, privilege escalation ... on the Security dashboard)
//
// "Critical" is a SQL event caught by a high-severity detection, "Monitored" one caught only by a medium/low-severity detection, "Normal" one caught
// by no detection (if an event is caught by several detections the highest severity counts). The scope is the same as the "SQL queries" count on the home page
// (request_type = DB_SQL); the window is aligned to hour buckets (hours whose bucket lies entirely in the window), so the card total
// does not exceed the SQL count above.

// homeClassCount is the number of SQL events in the window of one command class (SELECT/DML/DDL/DCL/TCL/EXEC/SESSION/PROC/ADMIN, OTHER or NONE).
type homeClassCount struct {
	Class string `json:"class"`
	Count uint64 `json:"count"`
}

// homePosture is the /api/v1/analytics/home-posture response.
type homePosture struct {
	WindowHours  int              `json:"window_hours"`
	SQLEvents    uint64           `json:"sql_events"`
	Normal       uint64           `json:"normal"`
	Watched      uint64           `json:"watched"`
	Critical     uint64           `json:"critical"`
	PolicyAlerts uint64           `json:"policy_alerts"` // Guardium policy alerts (severity > 0); not a SQL event, shown separately
	Status       string           `json:"status"`        // critical | watch | balanced
	Classes      []homeClassCount `json:"classes"`
	RollupReady  bool             `json:"rollup_ready"`
	AsOf         string           `json:"as_of,omitempty"` // the last ingest time the pre-aggregation processed
	// Clamped: the raw detection count exceeded the SQL total and the parts were fitted into the total (population mismatch; the percentage card must not trust this).
	Clamped bool `json:"clamped,omitempty"`
}

// homeWindowHours normalizes the window in the request: 24 (default) ... at most 1 year (8760). There is no all-time (2.0.98): the old
// "9999"/negative values count as 1 year.
func homeWindowHours(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 24
	}
	return db.ClampWindowHours(n)
}

// homeHourWindow is the window condition on the hour bucket column (col): the hours whose bucket starts inside the window. hours=0: all time.
func homeHourWindow(col string, hours int) string {
	return homeHourWindowCtx(context.Background(), col, hours)
}

// homeHourWindowCtx: the same condition; if the context has a closed range end (Custom range, 2.0.100) the window is relative to that end and bounded above.
func homeHourWindowCtx(ctx context.Context, col string, hours int) string {
	if hours <= 0 {
		return "1 = 1"
	}
	// The exact start of a custom range (2.0.107): from the hour bucket of the start (the same start as the total event count). If the start is not on the
	// hour, the events of that hour before the start are also counted (the hourly pre-aggregation cannot be split finer); on the hour both cards are the same.
	if start, ok := db.WindowStart(ctx); ok {
		w := fmt.Sprintf("%s >= toDateTime(%d)", col, start.Truncate(time.Hour).Unix())
		if end, ok := db.WindowEnd(ctx); ok {
			w += fmt.Sprintf(" AND %s < toDateTime(%d)", col, end.Unix())
		}
		return w
	}
	if end, ok := db.WindowEnd(ctx); ok {
		return fmt.Sprintf("%s > toDateTime(%d) - toIntervalHour(%d) AND %s < toDateTime(%d)", col, end.Unix(), hours, col, end.Unix())
	}
	return fmt.Sprintf("%s > now() - toIntervalHour(%d)", col, hours)
}

// homePatternDetectors splits the security dashboard's pattern detections by severity (high / other).
func homePatternDetectors() (high, other []string) {
	for _, d := range securityDetectors {
		if d.Basis != "pattern" {
			continue
		}
		if d.Severity == "high" {
			high = append(high, d.Key)
		} else {
			other = append(other, d.Key)
		}
	}
	return high, other
}

func sqlStringList(keys []string) string {
	q := make([]string, 0, len(keys))
	for _, k := range keys {
		q = append(q, "'"+strings.ReplaceAll(k, "'", "")+"'")
	}
	if len(q) == 0 {
		return "''"
	}
	return strings.Join(q, ",")
}

// finishHomePosture builds the normal share and the status from the raw counts (no DB; unit tested). Because the detection table is fed separately
// from SQL events (e.g. a DB_ACCESS row is also scanned), the number of flagged events cannot exceed the SQL total: it is clamped.
func finishHomePosture(p *homePosture) {
	if p.Critical > p.SQLEvents {
		p.Critical = p.SQLEvents
		p.Clamped = true
	}
	if p.Watched > p.SQLEvents-p.Critical {
		p.Watched = p.SQLEvents - p.Critical
		p.Clamped = true
	}
	p.Normal = p.SQLEvents - p.Critical - p.Watched
	// Invariant (protection): normal + monitored + critical == SQL total. The clamping above already establishes this; this check catches, before it reaches the response,
	// a future change that makes the parts deviate from the total (if the parts come from the total, everything is counted as "normal").
	if p.Normal+p.Watched+p.Critical != p.SQLEvents {
		p.Normal, p.Watched, p.Critical = p.SQLEvents, 0, 0
		p.Clamped = true
	}
	switch {
	case p.Critical > 0:
		p.Status = "critical"
	case p.Watched > 0 || p.PolicyAlerts > 0:
		p.Status = "watch"
	default:
		p.Status = "balanced"
	}
	sort.SliceStable(p.Classes, func(i, j int) bool { return p.Classes[i].Count > p.Classes[j].Count })
}

var homePostureCache struct {
	sync.Mutex
	m map[string]homePostureCacheEntry
}

type homePostureCacheEntry struct {
	p  homePosture
	at time.Time
}

const homePostureTTL = 30 * time.Second

func (gm *GuardiumManager) computeHomePosture(ctx context.Context, hours int) (homePosture, error) {
	conn := gm.Repo.Conn
	p := homePosture{WindowHours: db.ReportedWindowHours(ctx, hours), Classes: []homeClassCount{}}
	// The window is read with the same exact bounds as the home page's top totals (db.HomeWindow): full hour buckets from the summary, the leading part of a window that starts
	// mid-hour (and the trailing part of a closed range) from the raw table. Previously it started only from the first FULL hour and the breakdown fell below the SQL count above.
	win, err := gm.Repo.ResolveHomeWindow(ctx, hours)
	if err != nil {
		return p, err
	}
	fw := win.BucketCond("hour", 3600, false)
	edge := win.EdgeCond(3600)

	// A row with an empty class carries no command text (NONE: "no command text"); OTHER is only an unrecognized command. Edge: the same class
	// and event expression as in the summary feed (dashFactsSQL); since the edge is small, FINAL (newest version per event).
	rows, err := conn.Query(ctx, `SELECT c, sum(n) FROM (
			SELECT if(cls = '', 'NONE', cls) AS c, toUInt64(sum(events + folded)) AS n FROM dash_facts_hourly WHERE `+fw+` AND request_type = 'DB_SQL' GROUP BY c
			UNION ALL
			SELECT if(cls = '', 'NONE', cls) AS c, toUInt64(count() + sumIf(toUInt64(event_count) - 1, event_count > 1)) AS n FROM (
				SELECT if(request_type IN ('DB_SQL','DB_ACCESS'), `+commandClassExpr()+`, '') AS cls, event_count
				FROM global_db_activity_logs FINAL WHERE (`+edge+`) AND request_type = 'DB_SQL') GROUP BY c
		) GROUP BY c`)
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var c homeClassCount
		if rows.Scan(&c.Class, &c.Count) == nil && c.Count > 0 {
			p.Classes = append(p.Classes, c)
			p.SQLEvents += c.Count
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return p, err
	}

	if err := conn.QueryRow(ctx, `SELECT (SELECT coalesce(sum(events), 0) FROM dash_facts_hourly WHERE `+fw+` AND request_type = 'POLICY_VIOLATION' AND severity NOT IN ('', '0'))
		+ (SELECT uniqExact(log_id) FROM global_db_activity_logs WHERE (`+edge+`) AND request_type = 'POLICY_VIOLATION' AND severity NOT IN ('', '0'))`).Scan(&p.PolicyAlerts); err != nil {
		return p, err
	}

	high, other := homePatternDetectors()
	hitsQ := fmt.Sprintf(`SELECT countIf(hi), countIf(NOT hi) FROM (
		SELECT log_id, max(detector IN (%s)) AS hi FROM dash_sec_hits
		WHERE %s AND detector IN (%s) GROUP BY log_id)`,
		sqlStringList(high), win.EventCond("ts"), sqlStringList(append(append([]string{}, high...), other...)))
	if err := conn.QueryRow(ctx, hitsQ).Scan(&p.Critical, &p.Watched); err != nil {
		return p, err
	}
	finishHomePosture(&p)
	return p, nil
}

// HomePostureHandler: GET /api/v1/analytics/home-posture?hours=24|168|720|8760 (at most 1 year)
func (gm *GuardiumManager) HomePostureHandler(w http.ResponseWriter, r *http.Request) {
	if gm == nil || gm.Repo == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("ClickHouse bağlantısı yok", "No ClickHouse connection"))
		return
	}
	q := r.URL.Query()
	wctx, hours := db.WindowFromQuery(r.Context(), q.Get("from"), q.Get("to"), homeWindowHours(q.Get("hours")))
	st := currentDashStatus()
	key := fmt.Sprintf("%d:%d", hours, st.Watermark) + db.WindowKey(wctx)

	homePostureCache.Lock()
	if e, ok := homePostureCache.m[key]; ok && time.Since(e.at) < homePostureTTL {
		homePostureCache.Unlock()
		writeJSON(w, http.StatusOK, e.p)
		return
	}
	homePostureCache.Unlock()

	ctx, cancel := context.WithTimeout(wctx, 30*time.Second)
	defer cancel()
	if err := gm.ensureDashTables(ctx); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("özet tabloları hazır değil: ", "summary tables are not ready: ", err))
		return
	}
	p, err := gm.computeHomePosture(ctx, hours)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("güvenlik duruşu hesaplanamadı: ", "security posture could not be computed: ", err))
		return
	}
	p.RollupReady = st.Ready
	if st.Watermark > 0 {
		p.AsOf = time.UnixMilli(st.Watermark).UTC().Format(time.RFC3339)
	}

	homePostureCache.Lock()
	if homePostureCache.m == nil || len(homePostureCache.m) > 64 {
		homePostureCache.m = map[string]homePostureCacheEntry{}
	}
	homePostureCache.m[key] = homePostureCacheEntry{p: p, at: time.Now()}
	homePostureCache.Unlock()
	writeJSON(w, http.StatusOK, p)
}

// LiveFeedHandler: GET /api/v1/analytics/live-feed - the silence state of live stream sources (the warning strip on the home page and in Dashboards).
func (gm *GuardiumManager) LiveFeedHandler(w http.ResponseWriter, r *http.Request) {
	if gm == nil || gm.Repo == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("ClickHouse bağlantısı yok", "No ClickHouse connection"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	st, err := gm.Repo.GetLiveFeedStatus(ctx)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("canlı akış durumu alınamadı: ", "live stream status could not be retrieved: ", err))
		return
	}
	writeJSON(w, http.StatusOK, st)
}

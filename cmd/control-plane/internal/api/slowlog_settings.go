// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Slow operation logs and statement durations (S6, 2.0.101; docs/plans/SESSIONS_AND_SLOWLOGS_2_0_101.md):
//
//	GET  /api/v1/ingest/slowlogs          setting + the measurements written in the last 24 hours + the dropped ones (Pipeline "slowlog" counters)
//	PUT  /api/v1/ingest/slowlogs          setting (admin only; written to the audit record)
//	GET  /api/v1/analytics/slow-queries   Dashboards -> Slow queries: the slowest by SQL pattern (top-N), the latest measurements
//
// The setting is in the system_settings "slowlog_ingest" key; the worker reads it every 30 s (worker.StartSlowlogSettingsLoader). The default is everything off.
// The slow query view shows the SQL text as a pattern stripped of constants (internal/sqlkey): values (national ID, card no ...) are not visible.

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/sqlkey"
	"github.com/qubesight/control-plane/internal/worker"
)

type slowlogKindStat struct {
	Kind    string `json:"kind"`
	Written uint64 `json:"written_24h"`
	Dropped int64  `json:"dropped_24h"`
}

func (a *Assurance) slowlogDB() *sql.DB {
	if a == nil || a.GM == nil {
		return nil
	}
	return a.GM.getDB()
}

// SlowlogSettingsHandler: GET/PUT /api/v1/ingest/slowlogs.
func (a *Assurance) SlowlogSettingsHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	dbx := a.slowlogDB()
	switch r.Method {
	case http.MethodPut:
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		var in worker.SlowlogSettings
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("Geçersiz istek: ", "Invalid request: ", err))
			return
		}
		if in.RatePerSec < 0 || in.RatePerSec > 100000 {
			writeJSONErrorLoc(w, http.StatusBadRequest, Lf("Hız sınırı 0–100000 olmalı (0 = varsayılan 500).", "The rate limit must be 0–100000 (0 = default 500)."))
			return
		}
		in.PGLogLinePrefix = strings.TrimRight(in.PGLogLinePrefix, "\r\n")
		if err := worker.ValidatePgLogLinePrefix(in.PGLogLinePrefix); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("log_line_prefix kullanılamaz: ", "log_line_prefix cannot be used: ", err))
			return
		}
		if dbx == nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, Lf("Ayar veritabanı yok.", "The settings database is not available."))
			return
		}
		b, _ := json.Marshal(in)
		if _, err := dbx.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, worker.SlowlogSettingsKey, string(b)); err != nil {
			a.auditReq(r, "pipeline", "slowlog_settings", "failure", "slowlog_ingest", "", map[string]any{"error": trimText(err.Error(), 200)})
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Ayar kaydedilemedi: ", "The setting could not be saved: ", err))
			return
		}
		worker.SetSlowlogSettings(in)
		a.auditReq(r, "pipeline", "slowlog_settings", "success", "slowlog_ingest", "", map[string]any{
			"pg_duration": in.PGDuration, "mysql_slow": in.MySQLSlow, "mongo_slow": in.MongoSlow, "rate_per_sec": in.RatePerSec,
			"pg_log_line_prefix": in.PGLogLinePrefix})
		writeJSON(w, http.StatusOK, map[string]any{"settings": in})
	case http.MethodGet:
		set, err := worker.LoadSlowlogSettings(ctx, dbx)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("Ayar okunamadı: ", "The setting could not be read: ", err))
			return
		}
		stats := map[string]*slowlogKindStat{}
		for _, k := range []string{worker.MetricPGDuration, worker.MetricMySQLSlow, worker.MetricMongoSlow} {
			stats[k] = &slowlogKindStat{Kind: k}
		}
		if a.GM != nil && a.GM.Repo != nil && a.GM.Repo.Conn != nil {
			if rows, err := a.GM.Repo.Conn.Query(ctx, `SELECT kind, uniqExact(metric_id) FROM statement_metrics_v1 WHERE inserted_at >= now64(3) - INTERVAL 1 DAY GROUP BY kind`); err == nil {
				for rows.Next() {
					var k string
					var n uint64
					if rows.Scan(&k, &n) == nil {
						if s, ok := stats[k]; ok {
							s.Written = n
						}
					}
				}
				rows.Close()
			}
		}
		if dbx != nil {
			if rows, err := dbx.QueryContext(ctx, `SELECT rule, SUM(n) FROM pipeline_drop_counts WHERE kind = $1 AND bucket >= NOW() - INTERVAL '1 day' GROUP BY rule`, worker.DropKindSlowlog); err == nil {
				for rows.Next() {
					var rule string
					var n int64
					if rows.Scan(&rule, &n) == nil {
						k, _, _ := strings.Cut(rule, ":")
						if s, ok := stats[k]; ok {
							s.Dropped += n
						}
					}
				}
				rows.Close()
			}
		}
		out := []slowlogKindStat{}
		for _, k := range []string{worker.MetricPGDuration, worker.MetricMySQLSlow, worker.MetricMongoSlow} {
			out = append(out, *stats[k])
		}
		writeJSON(w, http.StatusOK, map[string]any{"settings": set, "stats": out, "default_rate_per_sec": worker.DefaultSlowlogRate})
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, Lf("Yöntem desteklenmiyor.", "Method not allowed."))
	}
}

type slowQueryGroup struct {
	Kind         string  `json:"kind"`
	Pattern      string  `json:"pattern"`
	Count        uint64  `json:"count"`
	AvgMs        float64 `json:"avg_ms"`
	P95Ms        float64 `json:"p95_ms"`
	MaxMs        float64 `json:"max_ms"`
	RowsExamined float64 `json:"rows_examined_avg"`
	Server       string  `json:"server"`
	DbUser       string  `json:"db_user"`
	DbName       string  `json:"db_name"`
	LastSeen     string  `json:"last_seen"`
}

// SlowQueriesHandler: GET /api/v1/analytics/slow-queries?hours=24&kind=&limit=10 - the slowest by SQL pattern.
func (a *Assurance) SlowQueriesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, Lf("Yöntem desteklenmiyor.", "Method not allowed."))
		return
	}
	if a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, Lf("ClickHouse yok.", "ClickHouse is not available."))
		return
	}
	q := r.URL.Query()
	hours, _ := strconv.Atoi(q.Get("hours"))
	if hours <= 0 {
		hours = 24
	}
	if hours > 24*90 {
		hours = 24 * 90
	}
	// Custom range (from/to, the dashboard's common window): if given hours is ignored; an empty "to" counts as now.
	var from, to time.Time
	custom := false
	if f, ok := parseDashTime(q.Get("from")); ok {
		to = time.Now().UTC()
		if t, ok2 := parseDashTime(q.Get("to")); ok2 {
			to = t
		}
		if to.Before(f) {
			f, to = to, f
		}
		from, custom = f, true
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	kind := q.Get("kind")
	switch kind {
	case "", worker.MetricPGDuration, worker.MetricMySQLSlow, worker.MetricMongoSlow:
	default:
		writeJSONErrorLoc(w, http.StatusBadRequest, Lf("Geçersiz tür.", "Invalid kind."))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	where := "event_time >= now64(3) - INTERVAL ? HOUR AND duration_ms >= 0"
	args := []any{hours}
	if custom {
		where = "event_time >= parseDateTime64BestEffort(?, 3, 'UTC') AND event_time <= parseDateTime64BestEffort(?, 3, 'UTC') AND duration_ms >= 0"
		args = []any{from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05")}
	}
	if kind != "" {
		where += " AND kind = ?"
		args = append(args, kind)
	}
	// The option lists (the database / user dropdowns) are computed by window and type, WITHOUT the database/user filter: when a filter is
	// selected the lists do not narrow. The filter is applied to the measurement rows (not to the per-pattern sample): if several users or
	// databases ran the same pattern each is found under its own filter.
	optWhere, optArgs := where, append([]any(nil), args...)
	dimWhere, dimArgs := slowDimFilter(q.Get("db_name"), q.Get("db_user"))
	where += dimWhere
	args = append(args, dimArgs...)
	// Sample user/database per pattern: the first non-empty value (the MySQL log writes the "use <db>;" line only when the database changes; if an empty value were
	// chosen as the sample the filled rows would become invisible).
	rows, err := a.GM.Repo.Conn.Query(ctx, `SELECT kind, query_hash, any(sql_text), count(), avg(duration_ms), quantile(0.95)(duration_ms), max(duration_ms),
		avgIf(toFloat64(rows_examined), rows_examined >= 0), any(server_hostname), anyIf(db_user, db_user != ''), anyIf(db_name, db_name != ''), toString(max(event_time))
		FROM statement_metrics_v1 FINAL WHERE `+where+` GROUP BY kind, query_hash ORDER BY max(duration_ms) DESC LIMIT `+strconv.Itoa(limit)+
		` SETTINGS max_execution_time = 15`, args...)
	if err != nil {
		if strings.Contains(err.Error(), "UNKNOWN_TABLE") || strings.Contains(err.Error(), "doesn't exist") {
			writeJSON(w, http.StatusOK, map[string]any{"groups": []slowQueryGroup{}, "hours": hours, "table_missing": true})
			return
		}
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Yavaş sorgular okunamadı: ", "Slow queries could not be read: ", err))
		return
	}
	defer rows.Close()
	groups := []slowQueryGroup{}
	for rows.Next() {
		var g slowQueryGroup
		var hash, text string
		var ex float64
		if err := rows.Scan(&g.Kind, &hash, &text, &g.Count, &g.AvgMs, &g.P95Ms, &g.MaxMs, &ex, &g.Server, &g.DbUser, &g.DbName, &g.LastSeen); err != nil {
			continue
		}
		if ex == ex { // if not NaN
			g.RowsExamined = ex
		}
		g.Pattern = trimText(sqlkey.Key(text), 400)
		if g.Pattern == "" {
			g.Pattern = "(metinsiz süre satırı · duration only)"
		}
		groups = append(groups, g)
	}
	databases, users := []string{}, []string{}
	if orows, oerr := a.GM.Repo.Conn.Query(ctx, `SELECT groupUniqArrayIf(200)(db_name, db_name != ''), groupUniqArrayIf(200)(db_user, db_user != '')
		FROM statement_metrics_v1 FINAL WHERE `+optWhere+` SETTINGS max_execution_time = 15`, optArgs...); oerr == nil {
		if orows.Next() {
			var d, u []string
			if orows.Scan(&d, &u) == nil {
				databases, users = d, u
			}
		}
		orows.Close()
	}
	sort.Strings(databases)
	sort.Strings(users)
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups, "hours": hours, "databases": databases, "users": users})
}

// slowDimFilter: the WHERE addition for the database / user filters (an empty value means no filter; the values are bound parameters).
func slowDimFilter(dbName, dbUser string) (string, []any) {
	var sb strings.Builder
	var args []any
	if v := strings.TrimSpace(dbName); v != "" && len(v) <= 256 {
		sb.WriteString(" AND db_name = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(dbUser); v != "" && len(v) <= 256 {
		sb.WriteString(" AND db_user = ?")
		args = append(args, v)
	}
	return sb.String(), args
}

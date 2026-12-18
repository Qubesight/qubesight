// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/chmirror"
)

type ClickHouseRepo struct {
	Conn driver.Conn

	// Dashboard snapshot cache: the "keep the previous computation, add only the fresh part"
	// pattern - while the computation is cheap (aggregate table) the round trip
	// to ClickHouse can be expensive (remote control-plane). The background
	// refresher refreshes the snapshot within the TTL; UI requests return from memory.
	dashCacheMu  sync.RWMutex
	dashCache    map[string]dashCacheEntry
	dashCacheTTL time.Duration
	dashWarming  bool
	dashStopWarm chan struct{}
	// dashDemand: the last moment the dashboard window (hours) was requested. The refresher refreshes only the watched windows often (dashDemandWindow).
	dashDemand map[int]time.Time
	dashWarmed map[int]bool // windows the refresher refreshes
	// statsTotal: the all-time event total (activity_stats_v2), shared across windows for statsTotalTTL.
	statsTotal   uint64
	statsTotalAt time.Time
	// sqlTotal: all-time number of DB_SQL events (raw table, whole-table read), shared by every window for sqlTotalTTL.
	sqlTotal   uint64
	sqlTotalAt time.Time
}

// sqlTotalTTL: the all-time DB_SQL count reads the WHOLE raw table (lab, 7.6 million rows: 288 MiB and 1.1-3.9 s per read). Until 2.0.140 every
// refresh of every watched window read it again (every 20 s while a person had the Activity summary open), although no screen shows the
// all-time figure. It is now read at most once per sqlTotalTTL; the window's own count reads only the window (lab, 24 h: 577 KiB, 13 ms).
const sqlTotalTTL = 10 * time.Minute

// statsTotalTTL: so that each window does not merge the all-time total separately (lab: the union of 900 thousand states 7 s; three times per round).
const statsTotalTTL = 60 * time.Second

// The refresher works on demand: if the dashboard was requested within the last dashDemandWindow the window is refreshed every round (20 s), if not,
// once per dashIdleRefresh. A read returns at once a snapshot younger than dashStaleMax (a window that starts to be watched is refreshed in the next round).
// 2.0.60 lab: four windows were recomputed from the raw table with uniqExact every 20 s; while nobody looked at the dashboard ClickHouse was busy with these queries for
// ~3,100 s per hour and Q&A/reports were slow.
const (
	dashDemandWindow = 5 * time.Minute
	dashIdleRefresh  = 10 * time.Minute
	dashStaleMax     = 15 * time.Minute
)

type dashCacheEntry struct {
	payload interface{}
	at      time.Time
}

// dashCacheGet: returns the snapshot within the TTL (nil if none).
func (r *ClickHouseRepo) dashCacheGet(key string) interface{} {
	r.dashCacheMu.RLock()
	defer r.dashCacheMu.RUnlock()
	if r.dashCache == nil {
		return nil
	}
	e, ok := r.dashCache[key]
	if !ok || time.Since(e.at) > r.dashCacheTTL {
		return nil
	}
	return e.payload
}

func (r *ClickHouseRepo) dashCacheSet(key string, payload interface{}) {
	r.dashCacheMu.Lock()
	defer r.dashCacheMu.Unlock()
	if r.dashCache == nil {
		r.dashCache = make(map[string]dashCacheEntry)
	}
	r.dashCache[key] = dashCacheEntry{payload: payload, at: time.Now()}
}

// dashCacheGetStale: if the refresher keeps the window fresh it returns a snapshot younger than dashStaleMax and records that the window was requested;
// for other windows it is like dashCacheGet. The second value (usable) is whether the view can be served as it is: a view older than the TTL
// is served only if the window is already watched (requested within the last dashDemandWindow, the refresher refreshes it every round). The
// old view of an unwatched window (e.g. "0 events" computed at startup before data arrived) is not shown at the first visit: the caller computes fresh and falls back to this view only if the computation
// fails (2.0.111: the Activity Summary showed 0 events at the first visit after data arrived).
func (r *ClickHouseRepo) dashCacheGetStale(key string, hours int) (interface{}, bool) {
	r.dashCacheMu.Lock()
	defer r.dashCacheMu.Unlock()
	maxAge := r.dashCacheTTL
	watched := false
	if r.dashWarmed[hours] {
		prev, seen := r.dashDemand[hours]
		watched = seen && time.Since(prev) <= dashDemandWindow
		r.dashDemand[hours] = time.Now()
		maxAge = dashStaleMax
	}
	e, ok := r.dashCache[key]
	if !ok {
		return nil, false
	}
	age := time.Since(e.at)
	if age > maxAge {
		return nil, false
	}
	return e.payload, age <= r.dashCacheTTL || watched
}

// dashFreshTimeout: the upper limit of the synchronous computation done instead of the old view of an unwatched window; if exceeded the old view is served.
const dashFreshTimeout = 20 * time.Second

// dashNeedsWarm: refreshed if the window is watched or has no snapshot / is older than dashIdleRefresh.
func (r *ClickHouseRepo) dashNeedsWarm(hours int) bool {
	r.dashCacheMu.RLock()
	defer r.dashCacheMu.RUnlock()
	if time.Since(r.dashDemand[hours]) <= dashDemandWindow {
		return true
	}
	ov, ok1 := r.dashCache[fmt.Sprintf("ov:%d", hours)]
	hm, ok2 := r.dashCache[fmt.Sprintf("hm:%d", hours)]
	return !ok1 || !ok2 || time.Since(ov.at) > dashIdleRefresh || time.Since(hm.at) > dashIdleRefresh
}

func (r *ClickHouseRepo) cachedStatsTotal() (uint64, bool) {
	r.dashCacheMu.RLock()
	defer r.dashCacheMu.RUnlock()
	return r.statsTotal, !r.statsTotalAt.IsZero() && time.Since(r.statsTotalAt) <= statsTotalTTL
}

func (r *ClickHouseRepo) setStatsTotal(v uint64) {
	r.dashCacheMu.Lock()
	defer r.dashCacheMu.Unlock()
	r.statsTotal, r.statsTotalAt = v, time.Now()
}

// InvalidateDashCache drops all dashboard snapshots (after wipe-logs etc.).
func (r *ClickHouseRepo) InvalidateDashCache() {
	r.dashCacheMu.Lock()
	defer r.dashCacheMu.Unlock()
	r.dashCache = make(map[string]dashCacheEntry)
	r.statsTotalAt = time.Time{}
	r.sqlTotalAt = time.Time{}
}

// StartDashWarmer precomputes the dashboard windows in the background (on demand: dashDemandWindow); this way UI requests are served almost
// always from memory (~0ms).
func (r *ClickHouseRepo) StartDashWarmer(windows []int) {
	r.dashCacheMu.Lock()
	if r.dashWarming {
		r.dashCacheMu.Unlock()
		return
	}
	r.dashWarming = true
	r.dashCacheTTL = 90 * time.Second
	r.dashDemand, r.dashWarmed = make(map[int]time.Time), make(map[int]bool)
	for _, h := range windows {
		r.dashWarmed[h] = true
	}
	stop := make(chan struct{})
	r.dashStopWarm = stop
	r.dashCacheMu.Unlock()

	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		warm := func() {
			for _, h := range windows {
				select {
				case <-stop:
					return
				default:
				}
				if !r.dashNeedsWarm(h) {
					continue
				}
				// The all-time window can exceed 30 s on a large installation (lab: 35 s); with a short limit it would never enter the cache and would be
				// recomputed every round.
				ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
				if ov, err := r.getOverviewSnapshot(ctx, h); err == nil {
					r.dashCacheSet(fmt.Sprintf("ov:%d", h), ov)
				}
				if points, err := r.getHeatmapSnapshot(ctx, h); err == nil {
					r.dashCacheSet(fmt.Sprintf("hm:%d", h), points)
				}
				cancel()
			}
		}
		warm()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				warm()
			}
		}
	}()
}

// ConfiguredDatabase is the database name the product uses, from the environment variables (CLICKHOUSE_DB, CLICKHOUSE_DATABASE) (default "default").
func ConfiguredDatabase() string {
	database := strings.TrimSpace(os.Getenv("CLICKHOUSE_DB"))
	if database == "" {
		database = strings.TrimSpace(os.Getenv("CLICKHOUSE_DATABASE"))
	}
	if database == "" {
		database = "default"
	}
	return database
}

// clickhouseOptions builds the connection options with the product's ClickHouse credentials (CLICKHOUSE_USER / password file or environment).
func clickhouseOptions(addr, database string) (*clickhouse.Options, error) {
	username := strings.TrimSpace(os.Getenv("CLICKHOUSE_USER"))
	if username == "" {
		username = "default"
	}
	// The password is not embedded in code (it used to default to "qubesight", which was a password known to everyone in the repository): the installation provides CLICKHOUSE_PASSWORD or
	// CLICKHOUSE_PASSWORD_FILE; if neither exists an empty password is tried and a server with a password rejects it.
	password := ""
	if passwordFile := strings.TrimSpace(os.Getenv("CLICKHOUSE_PASSWORD_FILE")); passwordFile != "" {
		data, err := os.ReadFile(passwordFile)
		if err != nil {
			return nil, fmt.Errorf("read ClickHouse password file: %w", err)
		}
		password = strings.TrimSpace(string(data))
	} else if configuredPassword, exists := os.LookupEnv("CLICKHOUSE_PASSWORD"); exists {
		password = configuredPassword
	}
	return &clickhouse.Options{
		Addr: []string{addr},
		Auth: clickhouse.Auth{
			Database: database,
			Username: username,
			Password: password,
		},
		// Restore/ingest batches carry highly compressible text such as sql_query + raw_payload;
		// ZSTD shrinks the transfer 5-10x even when the network is slow.
		Compression:     clickhouseCompression(),
		MaxOpenConns:    100,
		MaxIdleConns:    50,
		ConnMaxLifetime: 10 * time.Minute,
		DialTimeout:     25 * time.Second,
	}, nil
}

func NewClickHouseRepo(addr string) (*ClickHouseRepo, error) {
	opts, err := clickhouseOptions(addr, ConfiguredDatabase())
	if err != nil {
		return nil, err
	}
	conn, err := chmirror.Open(opts)
	if err != nil {
		return nil, err
	}
	// Cluster mode (Enterprise): tables created while running become replicated on every node through the same Keeper path (clickhouse_cluster_ee.go).
	conn = clusterWrap(conn, opts.Auth.Database)
	// Memory settings are set according to the server's real ceiling; a repeatable query that hits the memory limit is retried with less memory (chmem).
	return &ClickHouseRepo{Conn: chmem.Wrap(conn)}, nil
}

// OpenConnForDatabase opens a separate connection to the same server and with the same credentials as the product but with ANOTHER default database.
// Settings -> Benchmark uses it to run the ingest path in an isolated database without touching real data: unqualified table names on the write path fall into that database.
func OpenConnForDatabase(addr, database string, maxConns int) (clickhouse.Conn, error) {
	opts, err := clickhouseOptions(addr, database)
	if err != nil {
		return nil, err
	}
	if maxConns > 0 {
		opts.MaxOpenConns = maxConns
		if opts.MaxIdleConns > maxConns {
			opts.MaxIdleConns = maxConns
		}
	}
	conn, err := chmirror.Open(opts)
	if err != nil {
		return nil, err
	}
	return chmem.Wrap(conn), nil
}

type HeatmapPoint struct {
	Timestamp time.Time `json:"timestamp"`
	LogSource string    `json:"log_source"`
	Kind      string    `json:"kind"` // live | archive (from the source prefix; see ArchiveSourceSQL)
	Count     uint64    `json:"count"`
}

// heatmapKindSQL is the kind of a heatmap point: rows restored from the archive / historical load are "archive", the others "live".
const heatmapKindSQL = "if(" + ArchiveSourceSQL + ", 'archive', 'live')"

// getHeatmapFromStats: heatmap points from activity_stats_v2.
// The bucket and the window are by event time (sql_timestamp -> ts5_sql String ISO).
func (r *ClickHouseRepo) getHeatmapFromStats(ctx context.Context, hours int) ([]HeatmapPoint, error) {
	var query string
	switch {
	case hours <= 0 || hours == 24:
		query = `SELECT parseDateTimeBestEffort(ts5_sql), log_source, ` + heatmapKindSQL + ` AS kind, sum(cnt) FROM activity_stats_v2 WHERE ts5_sql >= formatDateTime(` + nowSQL(ctx) + ` - INTERVAL 1 DAY, '%Y-%m-%d %H:%i:%S')` + upperStrSQL(ctx, "ts5_sql") + ` GROUP BY ts5_sql, log_source, kind ORDER BY ts5_sql ASC`
	default:
		// Every window longer than 24 hours is an hourly bucket; the window is always bounded (at most 1 year, ClampWindowHours): no all-time read (2.0.98).
		// A custom range longer than 1 year is returned as daily buckets (a multi-year hourly series would be tens of thousands of points); the UI draws daily from 60 days on.
		bucketFn := "toStartOfHour"
		if LongWindow(ctx) {
			bucketFn = "toStartOfDay"
		}
		query = fmt.Sprintf(`SELECT %s(parseDateTimeBestEffort(ts5_sql)) h, log_source, %s AS kind, sum(cnt) FROM activity_stats_v2 WHERE ts5_sql >= formatDateTime(%s, '%%Y-%%m-%%d %%H:%%i:%%S')%s GROUP BY h, log_source, kind ORDER BY h ASC`, bucketFn, heatmapKindSQL, windowStartBucketSQL(ctx, ClampWindowHours(hours), 5*time.Minute), upperStrSQL(ctx, "ts5_sql"))
	}
	rows, err := r.Conn.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := make([]HeatmapPoint, 0)
	for rows.Next() {
		var pt HeatmapPoint
		if err := rows.Scan(&pt.Timestamp, &pt.LogSource, &pt.Kind, &pt.Count); err != nil {
			return nil, err
		}
		points = append(points, pt)
	}
	// A read cut in the middle of the stream (chmem memory attempts finished, network error) is visible only through Err: the incomplete points do not enter the cache.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return points, nil
}

// MaxWindowHours: the upper limit of relative dashboard windows (last 1 year). "All" (all time) was removed in 2.0.98 (user decision):
// an unbounded scan over TBs of data is dangerous at the customer; for older data an explicit start-end (custom range) is selected.
const MaxWindowHours = 8760

// ClampWindowHours converts the number of hours in the request to a safe window: 0 -> 24 (default), the old "all time" values (9999, negative)
// and windows longer than 1 year -> 1 year. Old links and requests in the cache do not break, they are only limited to 1 year.
func ClampWindowHours(h int) int {
	switch {
	case h == 0:
		return 24
	case h < 0 || h > MaxWindowHours:
		return MaxWindowHours
	}
	return h
}

func (r *ClickHouseRepo) GetHeatmap(ctx context.Context, hours int) ([]HeatmapPoint, error) {
	hours = ClampWindowHours(hours)
	hkey := fmt.Sprintf("hm:%d", hours) + WindowKey(ctx)
	c, usable := r.dashCacheGetStale(hkey, hours)
	stale, _ := c.([]HeatmapPoint)
	if usable && stale != nil {
		return stale, nil
	}
	if stale != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, dashFreshTimeout)
		defer cancel()
	}
	pts, err := r.getHeatmapSnapshot(ctx, hours)
	if err == nil {
		r.dashCacheSet(hkey, pts)
	} else if stale != nil {
		return stale, nil
	}
	return pts, err
}

func (r *ClickHouseRepo) getHeatmapSnapshot(ctx context.Context, hours int) ([]HeatmapPoint, error) {
	// Pre-aggregate path: 24h -> 5-minute, after that an hourly bucket. At 100TB
	// scale it ties the time to the aggregate size. If there is an error it falls back to the raw path.
	points, err := r.getHeatmapFromStats(ctx, hours)
	if err == nil {
		return points, nil
	}
	// A window longer than 1 year never falls back to the raw table (2.0.141): the error goes to the widget.
	if LongWindow(ctx) {
		return nil, fmt.Errorf("heatmap: %w", summaryOnly(ctx, err))
	}

	var query string
	if hours <= 0 || hours == 24 {
		query = `SELECT toStartOfMinute(sql_timestamp) as ts, log_source, ` + heatmapKindSQL + ` AS kind, count() FROM global_db_activity_logs WHERE sql_timestamp >= ` + nowSQL(ctx) + ` - INTERVAL 1 DAY` + upperSQL(ctx, "sql_timestamp") + ` GROUP BY ts, log_source, kind ORDER BY ts ASC`
	} else {
		// Hourly bucket; the window is always bounded (at most 1 year): no all-time scan on the raw table (2.0.98).
		query = fmt.Sprintf(`SELECT toStartOfHour(sql_timestamp) as ts, log_source, %s AS kind, count() FROM global_db_activity_logs WHERE sql_timestamp >= %s%s GROUP BY ts, log_source, kind ORDER BY ts ASC`, heatmapKindSQL, windowStartSQL(ctx, ClampWindowHours(hours)), upperSQL(ctx, "sql_timestamp"))
	}
	rows, err := r.Conn.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("heatmap query failed: %w", err)
	}
	defer rows.Close()

	points = make([]HeatmapPoint, 0)
	for rows.Next() {
		var pt HeatmapPoint
		if scanErr := rows.Scan(&pt.Timestamp, &pt.LogSource, &pt.Kind, &pt.Count); scanErr != nil {
			return nil, scanErr
		}
		points = append(points, pt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return points, nil
}

type Threat struct {
	EventTime    time.Time `json:"event_time"`
	LogSource    string    `json:"log_source"`
	DBUser       string    `json:"db_user"`
	ClientIP     string    `json:"client_ip"`
	QueryType    string    `json:"query_type"`
	SQLStatement string    `json:"sql_statement"`
	RiskScore    uint8     `json:"risk_score"`
}

// GetThreats is the "Recent Activity" list on the home page. The time is the event's own time (sql_timestamp): the ordering is by it too; when the ingestion time
// (received_at) was shown, rows that came in bulk from the archive looked unordered and inconsistent with the query volume range.
func (r *ClickHouseRepo) GetThreats(ctx context.Context) ([]Threat, error) {
	query := `SELECT sql_timestamp, log_source, db_user, client_ip, query_category, sql_query, risk_score FROM global_db_activity_logs WHERE log_source != 'Unknown' AND query_category != 'UNKNOWN' ORDER BY sql_timestamp DESC, received_at DESC LIMIT 50`
	rows, err := r.Conn.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("threats query failed: %w", err)
	}
	defer rows.Close()

	threats := make([]Threat, 0)
	for rows.Next() {
		var t Threat
		if err := rows.Scan(&t.EventTime, &t.LogSource, &t.DBUser, &t.ClientIP, &t.QueryType, &t.SQLStatement, &t.RiskScore); err != nil {
			return nil, err
		}
		threats = append(threats, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return threats, nil
}

// --- Dashboard overview (home page totals) ---

type TopCount struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"` // device source type: live|restore|backfill|kafka|''
	Count uint64 `json:"count"`
}

// DashboardOverview: "Total Queries" (TotalQueries*) is only DB_SQL events; the breakdown lists (Top*) count ALL event types in the window
// (SQL, session, error, policy violation, Guardium records) - the pre-aggregates do not separate the event type. The total above the lists on the screen is
// therefore TotalEvents*; a list row cannot be larger than it (the server also limits).
type DashboardOverview struct {
	TotalQueriesAllTime uint64     `json:"total_queries_all_time"`
	TotalQueriesWindow  uint64     `json:"total_queries_window"`
	TotalEventsAllTime  uint64     `json:"total_events_all_time"`
	TotalEventsWindow   uint64     `json:"total_events_window"`
	LiveEventsWindow    uint64     `json:"live_events_window"`    // from live stream sources (see ArchiveSourceSQL)
	ArchiveEventsWindow uint64     `json:"archive_events_window"` // restored from the archive / historical load
	WindowHours         int        `json:"window_hours"`
	EarliestLogTime     string     `json:"earliest_log_time"`
	LatestLogTime       string     `json:"latest_log_time"`
	ActiveDBsCount      uint64     `json:"active_dbs_count"`
	ActiveUsersCount    uint64     `json:"active_users_count"`
	ActiveSourcesCount  uint64     `json:"active_sources_count"`
	TopDevices          []TopCount `json:"top_devices"`           // source kolonundan (cihaz/kaynak)
	TopUsers            []TopCount `json:"top_users"`             // db_user
	TopDBs              []TopCount `json:"top_dbs"`               // db_name
	TopClients          []TopCount `json:"top_clients"`           // client_ip
	ComputedAt          string     `json:"computed_at,omitempty"` // snapshot computation time (cache transparency)
	// Approximate: the total events and list counts came from HyperLogLog summary states (uniqCombined64); only the raw part at the edges and the
	// SQL count are exact. The 24-hour window (small buckets, exact) is unmarked. ApproxRelError: the relative error bound (0.005 = +/-0.5%).
	Approximate    bool    `json:"approximate"`
	ApproxRelError float64 `json:"approx_rel_error,omitempty"`
}

// approxRelError: the documented worst-case relative error of uniqCombined64 states (measured: 0.04-0.4% in the lab).
const approxRelError = 0.005

// exactWindowSeconds: windows up to this duration (24 hours + rounding margin) are counted as exact: the buckets are small (5 min / hour), HLL is exact on small sets.
const exactWindowSeconds = 24*3600 + 60

// windowIsApproximate: true if the window's totals come from summary states and it exceeds 24 hours.
func (r *ClickHouseRepo) windowIsApproximate(w HomeWindow, hours int) bool {
	if w.All {
		return true
	}
	if w.End > 0 {
		return w.End-w.Start > exactWindowSeconds
	}
	return int64(hours)*3600 > exactWindowSeconds
}

// GetDashboardOverview returns the activity of the last N hours (or all time) with breakdowns.
// The hourly/5-min pre-aggregate table (activity_stats_v2*) is tried first - even at 100TB
// scale the query time stays bounded by the aggregate size; if the aggregate
// is missing/fails it falls back to the raw table path.
func (r *ClickHouseRepo) GetDashboardOverview(ctx context.Context, hours int) (*DashboardOverview, error) {
	hours = ClampWindowHours(hours) // no all-time window (2.0.98)
	key := fmt.Sprintf("ov:%d", hours) + WindowKey(ctx)
	c, usable := r.dashCacheGetStale(key, hours)
	stale, _ := c.(*DashboardOverview)
	if usable && stale != nil {
		return stale, nil
	}
	if stale != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, dashFreshTimeout)
		defer cancel()
	}
	ov, err := r.getOverviewSnapshot(ctx, hours)
	if err == nil && ov != nil {
		r.dashCacheSet(key, ov)
	} else if stale != nil {
		return stale, nil
	}
	return ov, err
}

func (r *ClickHouseRepo) getOverviewSnapshot(ctx context.Context, hours int) (*DashboardOverview, error) {
	ov, err := r.getOverviewFromStats(ctx, hours)
	if err == nil && ov != nil {
		return ov, nil
	}
	// A window longer than 1 year never falls back to the raw table (2.0.141): the error goes to the widget.
	if LongWindow(ctx) {
		if err == nil {
			err = errors.New("empty summary answer")
		}
		return nil, fmt.Errorf("overview: %w", summaryOnly(ctx, err))
	}
	return r.getOverviewFromRaw(ctx, hours)
}

// getOverviewFromStats: totals from activity_stats_v2 + activity_stats_dim_v2.
// The window filter is by the Timestamp (sql_timestamp) column in the log table -
// NOT the arrival time at QubeSight (received_at/ts5); old logs restored/loaded backwards
// are also counted with their real event times.
// In the stats tables the time columns are kept as String (ISO); ISO String
// comparison is equivalent to chronological ordering.
func (r *ClickHouseRepo) getOverviewFromStats(ctx context.Context, hours int) (*DashboardOverview, error) {
	isAllTime := hours >= 9999 || hours < 0
	if !isAllTime && hours == 0 {
		hours = 24
	}
	// The window is resolved once with its exact bounds (home_window.go): full 5 min / hour buckets from the summaries, the leading part that does not fit a bucket from the raw table;
	// totals, lists, unique counts and the SQL count are the same row set.
	win, err := r.ResolveHomeWindow(ctx, hours)
	if err != nil {
		return nil, err
	}
	const g5, g60 = int64(300), int64(3600)
	b5, e5 := win.BucketCond("ts5_sql", g5, true), win.EdgeCond(g5)
	bH, eH := win.BucketCond("hour_sql", g60, true), win.EdgeCond(g60)
	ov := &DashboardOverview{
		WindowHours: ReportedWindowHours(ctx, hours),
		TopDevices:  []TopCount{}, TopUsers: []TopCount{}, TopDBs: []TopCount{}, TopClients: []TopCount{},
		ComputedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if r.windowIsApproximate(win, hours) {
		ov.Approximate, ov.ApproxRelError = true, approxRelError
	}

	// Since the round trip cost can be high (the control-plane may connect to ClickHouse
	// remotely) the whole summary is fetched in a SINGLE query: window totals +
	// all time with scalar subqueries. The uniqs from the dim table + the raw edge with uniqExact.
	var (
		cnt, sqls, sessions, errs, sources, totalAll uint64
		users, dbs, clients                          uint64
		minT, maxT                                   time.Time
	)
	uniqDim := func(dim, rawCol, extra string) string {
		// Client: placeholders such as "Unknown", "(none)" count as a single value (ClientKeySQL); the list and the unique count use the same key.
		sv, rv := "val", rawCol
		if dim == "client" {
			sv, rv = ClientKeySQL("val"), ClientKeySQL(rawCol)
		}
		return fmt.Sprintf(`(SELECT uniqExact(val) FROM (SELECT %s AS val FROM activity_stats_dim_v2 WHERE dim = '%s' AND %s
			UNION ALL SELECT %s AS val FROM global_db_activity_logs WHERE (%s) AND %s != ''%s))`, sv, dim, bH, rv, eH, rawCol, extra)
	}
	sumQ := fmt.Sprintf(`
		SELECT s.cnt + e.cnt, s.sqls + e.sqls, s.sessions + e.sessions, s.errors + e.errors,
		       (SELECT uniqExact(source) FROM (SELECT source FROM activity_stats_v2 WHERE %[1]s UNION ALL SELECT source FROM global_db_activity_logs WHERE %[2]s)),
		       %[3]s, %[4]s, %[5]s,
		       s.minT, s.maxT
		FROM (SELECT coalesce(sum(cnt), 0) AS cnt, coalesce(sum(sqls), 0) AS sqls, coalesce(sum(sessions), 0) AS sessions, coalesce(sum(errors), 0) AS errors,
		             min(parseDateTimeBestEffort(ts5_sql)) AS minT, max(parseDateTimeBestEffort(ts5_sql)) AS maxT FROM activity_stats_v2 WHERE %[1]s) AS s,
		     (SELECT uniqExact(log_id) AS cnt, uniqExactIf(log_id, request_type = 'DB_SQL' OR sql_query != '') AS sqls,
		             uniqExactIf(log_id, request_type = 'SESSION_CONNECT' OR (sql_query = '' AND session_id != '')) AS sessions,
		             uniqExactIf(log_id, succeeded IN ('0','FALSE','false')) AS errors FROM global_db_activity_logs WHERE %[2]s) AS e`,
		b5, e5, uniqDim("user", "db_user", " AND db_user != 'unknown'"), uniqDim("db", "db_name", ""), uniqDim("client", "client_ip", ""))
	if err := r.Conn.QueryRow(ctx, sumQ).Scan(
		&cnt, &sqls, &sessions, &errs, &sources, &users, &dbs, &clients, &minT, &maxT); err != nil {
		return nil, err
	}
	// Buckets whose state is approximate (bulk loads) are counted exactly: the window total equals the report's count (overview_exact.go). A failed correction
	// keeps the summed figure (marked approximate for windows over 24 hours).
	// Not for a window longer than 1 year: the correction reads raw rows of every large bucket (summary-only rule); the figure stays the summed state, marked approximate.
	var bigDelta map[string]int64
	if !LongWindow(ctx) {
		bigDelta, _ = r.bigBucketCorrection(ctx, b5)
	}
	for _, d := range bigDelta {
		cnt = addDelta(cnt, d)
	}
	if isAllTime {
		totalAll = cnt
		r.setStatsTotal(cnt)
	} else if t, ok := r.cachedStatsTotal(); ok {
		totalAll = t
	} else {
		if err := r.Conn.QueryRow(ctx, "SELECT coalesce(sum(cnt), 0) FROM activity_stats_v2").Scan(&totalAll); err != nil {
			return nil, err
		}
		r.setStatsTotal(totalAll)
	}
	// "Total Queries" is only DB_SQL events (session, error, alarm and Guardium self-audit
	// rows are not included). Since the stats table does not separate the event type it is counted from the raw table.
	ov.TotalEventsAllTime = totalAll
	ov.TotalEventsWindow = cnt
	if isAllTime {
		ov.TotalEventsWindow = totalAll
	}
	sqlAll, sqlWin := r.countDBSQLWin(ctx, win)
	if LongWindow(ctx) {
		// The exact DB_SQL count reads the raw rows of the whole window; for a window longer than 1 year the summary's SQL count (DB_SQL or any row with command text) is used.
		sqlWin = sqls
	}
	ov.TotalQueriesAllTime = sqlAll
	if isAllTime {
		ov.TotalQueriesWindow = sqlAll
	} else {
		ov.TotalQueriesWindow = sqlWin
	}
	ov.ActiveDBsCount = dbs
	ov.ActiveUsersCount = users
	ov.ActiveSourcesCount = sources
	if !minT.IsZero() {
		ov.EarliestLogTime = minT.Format(time.RFC3339)
	}
	if !maxT.IsZero() {
		ov.LatestLogTime = maxT.Add(4*time.Minute + 59*time.Second).Format(time.RFC3339)
	}

	// The breakdowns in a single query (source + user/db/client) - the second and last round trip. Full buckets from the summary, the leading edge from the raw table; one count per event.
	breakdownQ := fmt.Sprintf(`
		SELECT d, if(d = 'client', %[5]s, val) AS v2, sum(c) AS c FROM (
			SELECT '__source' AS d, source AS val, sum(cnt) AS c FROM activity_stats_v2 WHERE %[1]s GROUP BY val
			UNION ALL
			SELECT '__source' AS d, source AS val, uniqExact(log_id) AS c FROM global_db_activity_logs WHERE %[2]s GROUP BY val
			UNION ALL
			SELECT dim AS d, val, sum(cnt) AS c FROM activity_stats_dim_v2 WHERE %[3]s GROUP BY dim, val
			UNION ALL
			SELECT dim AS d, val, uniqExact(log_id) AS c FROM global_db_activity_logs
			ARRAY JOIN ['user','db','client'] AS dim, [db_user, db_name, client_ip] AS val
			WHERE (%[4]s) AND val != '' AND NOT (dim = 'user' AND val = 'unknown') GROUP BY dim, val
		) GROUP BY d, v2 ORDER BY d, c DESC`, b5, e5, bH, eH, ClientKeySQL("val"))
	rows, err := r.Conn.Query(ctx, breakdownQ)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	top := map[string]*[]TopCount{"__source": &ov.TopDevices, "user": &ov.TopUsers, "db": &ov.TopDBs, "client": &ov.TopClients}
	emitted := map[string]int{}
	for rows.Next() {
		var d, val string
		var c uint64
		if err := rows.Scan(&d, &val, &c); err != nil {
			return nil, err
		}
		if d == "__source" {
			c = addDelta(c, bigDelta[val]) // same exact correction per source as the total
			// The live / archive share is summed over all sources (not only the first 8).
			if IsArchiveSource(val) {
				ov.ArchiveEventsWindow += c
			} else {
				ov.LiveEventsWindow += c
			}
		}
		dest, ok := top[d]
		if !ok || emitted[d] >= 8 {
			continue
		}
		// The HyperLogLog estimate (~0.2%) can push a row a few events above the total in a single-source window: it is capped by the total.
		if c > ov.TotalEventsWindow {
			c = ov.TotalEventsWindow
		}
		name, kind := val, ""
		if d == "__source" {
			if i := strings.Index(val, ":"); i > 0 {
				kind, name = val[:i], val[i+1:]
			}
		}
		*dest = append(*dest, TopCount{Name: name, Kind: kind, Count: c})
		emitted[d]++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(bigDelta) > 0 { // a corrected source may have changed places with a neighbour
		sort.SliceStable(ov.TopDevices, func(i, j int) bool { return ov.TopDevices[i].Count > ov.TopDevices[j].Count })
	}
	return ov, nil
}

// getOverviewFromRaw: the old raw-table path (fallback if there is no aggregate).
func (r *ClickHouseRepo) getOverviewFromRaw(ctx context.Context, hours int) (*DashboardOverview, error) {
	isAllTime := hours >= 9999 || hours < 0
	var window string
	if isAllTime {
		window = "1=1"
		hours = 9999
	} else {
		if hours == 0 {
			hours = 24
		}
		window = fmt.Sprintf("sql_timestamp >= %s", windowStartSQL(ctx, hours)) + upperSQL(ctx, "sql_timestamp")
	}

	ov := &DashboardOverview{
		WindowHours: ReportedWindowHours(ctx, hours),
		TopDevices:  []TopCount{}, TopUsers: []TopCount{}, TopDBs: []TopCount{}, TopClients: []TopCount{},
	}

	// Total database queries and window metrics
	ov.TotalQueriesAllTime, _ = r.countDBSQL(ctx, hours, true)

	if isAllTime {
		ov.TotalQueriesWindow = ov.TotalQueriesAllTime
		var minT, maxT time.Time
		_ = r.Conn.QueryRow(ctx, "SELECT count(), countIf("+ArchiveSourceSQL+"), min(sql_timestamp), max(sql_timestamp), uniqExact(db_name), uniqExact(db_user), uniqExact(source) FROM global_db_activity_logs FINAL").Scan(
			&ov.TotalEventsAllTime, &ov.ArchiveEventsWindow, &minT, &maxT, &ov.ActiveDBsCount, &ov.ActiveUsersCount, &ov.ActiveSourcesCount,
		)
		ov.TotalEventsWindow = ov.TotalEventsAllTime
		ov.LiveEventsWindow = ov.TotalEventsWindow - ov.ArchiveEventsWindow
		if !minT.IsZero() {
			ov.EarliestLogTime = minT.Format(time.RFC3339)
		}
		if !maxT.IsZero() {
			ov.LatestLogTime = maxT.Format(time.RFC3339)
		}
	} else {
		var minT, maxT time.Time
		_ = r.Conn.QueryRow(ctx, fmt.Sprintf("SELECT count(), countIf(%s), min(sql_timestamp), max(sql_timestamp), uniqExact(db_name), uniqExact(db_user), uniqExact(source) FROM global_db_activity_logs FINAL WHERE %s", ArchiveSourceSQL, window)).Scan(
			&ov.TotalEventsWindow, &ov.ArchiveEventsWindow, &minT, &maxT, &ov.ActiveDBsCount, &ov.ActiveUsersCount, &ov.ActiveSourcesCount,
		)
		ov.LiveEventsWindow = ov.TotalEventsWindow - ov.ArchiveEventsWindow
		_ = r.Conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL").Scan(&ov.TotalEventsAllTime)
		_, ov.TotalQueriesWindow = r.countDBSQL(ctx, hours, false)
		if !minT.IsZero() {
			ov.EarliestLogTime = minT.Format(time.RFC3339)
		}
		if !maxT.IsZero() {
			ov.LatestLogTime = maxT.Format(time.RFC3339)
		}
	}

	// Device/source: the source column has the form live:<ip> / restore:<device> / backfill:<ip> /
	// kafka:raw-db-logs; the prefix is extracted.
	rows, err := r.Conn.Query(ctx, fmt.Sprintf(`
		SELECT source, count() FROM global_db_activity_logs FINAL
		WHERE %s AND source != ''
		GROUP BY source ORDER BY count() DESC LIMIT 8`, window))
	if err != nil {
		return nil, fmt.Errorf("top devices query failed: %w", err)
	}
	for rows.Next() {
		var src string
		var c uint64
		if err := rows.Scan(&src, &c); err != nil {
			rows.Close()
			return nil, fmt.Errorf("top devices scan failed: %w", err)
		}
		kind := ""
		name := src
		if i := strings.Index(src, ":"); i > 0 {
			kind, name = src[:i], src[i+1:]
		}
		ov.TopDevices = append(ov.TopDevices, TopCount{Name: name, Kind: kind, Count: c})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, fmt.Errorf("top devices query failed: %w", err)
	}

	groups := []struct {
		field string
		out   *[]TopCount
	}{
		{"db_user", &ov.TopUsers},
		{"db_name", &ov.TopDBs},
		{"client_ip", &ov.TopClients},
	}
	for _, g := range groups {
		key := g.field
		if g.field == "client_ip" {
			key = ClientKeySQL(g.field) // placeholders become a single "Unknown" row (ClientKeySQL)
		}
		rows, err := r.Conn.Query(ctx, fmt.Sprintf(`
			SELECT %s AS k, count() FROM global_db_activity_logs FINAL
			WHERE %s AND %s != ''
			GROUP BY k ORDER BY count() DESC LIMIT 8`, key, window, g.field))
		if err != nil {
			return nil, fmt.Errorf("top %s query failed: %w", g.field, err)
		}
		for rows.Next() {
			var n string
			var c uint64
			if err := rows.Scan(&n, &c); err != nil {
				rows.Close()
				return nil, fmt.Errorf("top %s scan failed: %w", g.field, err)
			}
			*g.out = append(*g.out, TopCount{Name: n, Count: c})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("top %s query failed: %w", g.field, err)
		}
	}
	return ov, nil
}

// DimensionItem represents a single aggregated row for a dimension (e.g. user, DB, source, client IP).
type DimensionItem struct {
	Name         string  `json:"name"`
	Kind         string  `json:"kind,omitempty"`
	RawValue     string  `json:"raw_value,omitempty"`
	Count        uint64  `json:"count"`
	Percentage   float64 `json:"percentage"`
	FirstSeen    string  `json:"first_seen,omitempty"`
	LastSeen     string  `json:"last_seen,omitempty"`
	RelatedCount uint64  `json:"related_count"`
	RelatedLabel string  `json:"related_label"`
}

// DimensionResult holds the paginated response for a dashboard dimension.
type DimensionResult struct {
	Dimension          string          `json:"dimension"`
	DimensionTitle     string          `json:"dimension_title"`
	WindowHours        int             `json:"window_hours"`
	WindowTotalQueries uint64          `json:"window_total_queries"`
	TotalItems         int             `json:"total_items"`
	Page               int             `json:"page"`
	PageSize           int             `json:"page_size"`
	TotalPages         int             `json:"total_pages"`
	Items              []DimensionItem `json:"items"`
	// Approximate / RelatedUnavailable: a custom range longer than 1 year is read from the summary states (about +-0.5 %) and carries no related count.
	Approximate        bool `json:"approximate,omitempty"`
	RelatedUnavailable bool `json:"related_unavailable,omitempty"`
}

type dimCacheEntry struct {
	items       []DimensionItem
	windowTotal uint64
	cachedAt    time.Time
}

var (
	dimCacheLock sync.RWMutex
	dimCacheMap  = make(map[string]dimCacheEntry)
)

// GetDashboardDimension returns paginated and searchable items for a given dimension (users, dbs, sources, clients).
func (r *ClickHouseRepo) GetDashboardDimension(
	ctx context.Context,
	dimension string,
	hours int,
	page int,
	pageSize int,
	search string,
	bypassCache bool,
) (*DimensionResult, error) {
	hours = ClampWindowHours(hours) // no all-time window (2.0.98)
	// 1. Normalize parameters
	var field, relatedField, title, relatedLabel string
	dimLower := strings.ToLower(strings.TrimSpace(dimension))

	switch dimLower {
	case "users", "db_user", "user":
		field = "db_user"
		relatedField = "db_name"
		title = "Aktif Veritabanı Kullanıcıları"
		relatedLabel = "Veritabanı"
	case "dbs", "db_name", "database", "databases":
		field = "db_name"
		relatedField = "db_user"
		title = "Aktif Veritabanları"
		relatedLabel = "Kullanıcı"
	case "sources", "devices", "source", "device":
		field = "source"
		relatedField = "db_name"
		title = "Aktif Cihazlar ve Kaynaklar"
		relatedLabel = "Veritabanı"
	case "clients", "client_ip", "client", "ips":
		field = "client_ip"
		relatedField = "db_user"
		title = "Aktif İstemciler (Client IP)"
		relatedLabel = "Kullanıcı"
	default:
		field = "db_user"
		relatedField = "db_name"
		title = "Aktif Veritabanı Kullanıcıları"
		relatedLabel = "Veritabanı"
	}

	isAllTime := hours >= 9999 || hours < 0
	if isAllTime {
		hours = 9999
	} else if hours <= 0 {
		hours = 24
	}

	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	} else if pageSize > 100 {
		pageSize = 100
	}

	cacheKey := fmt.Sprintf("%s_%d", field, hours) + WindowKey(ctx)

	// 2. Check in-memory cache (30s TTL for fast zero-latency pagination and instant search)
	var allItems []DimensionItem
	var windowTotal uint64

	if !bypassCache {
		dimCacheLock.RLock()
		if entry, ok := dimCacheMap[cacheKey]; ok && time.Since(entry.cachedAt) < 30*time.Second {
			allItems = entry.items
			windowTotal = entry.windowTotal
		}
		dimCacheLock.RUnlock()
	}

	// 3. If not cached, query ClickHouse
	longWin := LongWindow(ctx)
	if allItems == nil && longWin {
		// A custom range longer than 1 year: summary tables only, never the raw table (2.0.141). A failed read is returned, not retried on the raw rows.
		var sErr error
		allItems, windowTotal, sErr = r.dimensionFromSummary(ctx, field, relatedLabel, hours)
		if sErr != nil {
			return nil, summaryOnly(ctx, sErr)
		}
		dimCacheLock.Lock()
		dimCacheMap[cacheKey] = dimCacheEntry{items: allItems, windowTotal: windowTotal, cachedAt: time.Now()}
		dimCacheLock.Unlock()
	}
	if allItems == nil {
		var window string
		if isAllTime {
			window = "1=1"
		} else {
			window = fmt.Sprintf("sql_timestamp >= %s", windowStartSQL(ctx, hours)) + upperSQL(ctx, "sql_timestamp")
		}

		// The window's event total: from the SAME exact set as the rows (unique event, event-time window). It used to be the sum of the summary states
		// (HyperLogLog, +/-0.5%; if the 5 min bucket started before the window the excess also came in) and the row counts were raw rows (a duplicate row counted twice):
		// the percentage and the row total did not match each other.
		if wErr := r.Conn.QueryRow(ctx, fmt.Sprintf("SELECT uniqExact(log_id) FROM global_db_activity_logs WHERE %s", window)).Scan(&windowTotal); wErr != nil {
			return nil, fmt.Errorf("dimension window total failed: %w", wErr)
		}
		if windowTotal == 0 {
			windowTotal = 1
		}

		keyExpr := field
		if field == "client_ip" {
			keyExpr = ClientKeySQL(field) // placeholders become a single "Unknown" row (ClientKeySQL)
		}
		query := fmt.Sprintf(`
			SELECT
				%s AS val,
				uniqExact(log_id) AS cnt,
				min(sql_timestamp) AS min_t,
				max(sql_timestamp) AS max_t,
				uniqExact(%s) AS rel_cnt
			FROM global_db_activity_logs
			WHERE %s AND %s != ''
			GROUP BY val
			ORDER BY cnt DESC
		`, keyExpr, relatedField, window, field)

		rows, err := r.Conn.Query(ctx, query)
		if err != nil {
			return nil, fmt.Errorf("dimension %s query failed: %w", field, err)
		}
		defer rows.Close()

		allItems = make([]DimensionItem, 0)
		for rows.Next() {
			var val string
			var cnt uint64
			var minT, maxT time.Time
			var relCnt uint64

			if err := rows.Scan(&val, &cnt, &minT, &maxT, &relCnt); err != nil {
				return nil, fmt.Errorf("dimension %s scan failed: %w", field, err)
			}

			kind := ""
			name := val
			if field == "source" {
				if idx := strings.Index(val, ":"); idx > 0 {
					kind = val[:idx]
					name = val[idx+1:]
				}
			}

			pct := (float64(cnt) / float64(windowTotal)) * 100.0
			firstSeen := ""
			lastSeen := ""
			if !minT.IsZero() {
				firstSeen = minT.Format(time.RFC3339)
			}
			if !maxT.IsZero() {
				lastSeen = maxT.Format(time.RFC3339)
			}

			allItems = append(allItems, DimensionItem{
				Name:         name,
				Kind:         kind,
				RawValue:     val,
				Count:        cnt,
				Percentage:   pct,
				FirstSeen:    firstSeen,
				LastSeen:     lastSeen,
				RelatedCount: relCnt,
				RelatedLabel: relatedLabel,
			})
		}
		// An interrupted read must not write an incomplete list to the cache.
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("dimension %s query failed: %w", field, err)
		}

		// Store in cache
		dimCacheLock.Lock()
		dimCacheMap[cacheKey] = dimCacheEntry{
			items:       allItems,
			windowTotal: windowTotal,
			cachedAt:    time.Now(),
		}
		dimCacheLock.Unlock()
	}

	// 4. Apply search filter
	filtered := allItems
	searchTrim := strings.ToLower(strings.TrimSpace(search))
	if searchTrim != "" {
		filtered = make([]DimensionItem, 0, len(allItems))
		for _, it := range allItems {
			if strings.Contains(strings.ToLower(it.Name), searchTrim) ||
				strings.Contains(strings.ToLower(it.Kind), searchTrim) ||
				strings.Contains(strings.ToLower(it.RawValue), searchTrim) {
				filtered = append(filtered, it)
			}
		}
	}

	// 5. Paginate
	totalItems := len(filtered)
	totalPages := (totalItems + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}

	start := (page - 1) * pageSize
	if start > totalItems {
		start = totalItems
	}
	end := start + pageSize
	if end > totalItems {
		end = totalItems
	}

	pageItems := filtered[start:end]
	if pageItems == nil {
		pageItems = []DimensionItem{} // never null in the JSON (the dashboard modal maps over it)
	}

	return &DimensionResult{
		Dimension:          dimLower,
		DimensionTitle:     title,
		WindowHours:        ReportedWindowHours(ctx, hours),
		WindowTotalQueries: windowTotal,
		TotalItems:         totalItems,
		Page:               page,
		PageSize:           pageSize,
		TotalPages:         totalPages,
		Items:              pageItems,
		Approximate:        longWin,
		RelatedUnavailable: longWin,
	}, nil
}

type PipelineTrace struct {
	LogID           string    `json:"log_id"`
	EventTime       time.Time `json:"event_time"`
	LogSource       string    `json:"log_source"`
	RawPayload      string    `json:"raw_payload"`
	QueryCategory   string    `json:"query_category"`
	AffectedTables  []string  `json:"affected_tables"`
	AffectedColumns []string  `json:"affected_columns"`
	SQLHash         string    `json:"sql_hash"`
	SQLStatement    string    `json:"sql_statement"`
	ServerType      string    `json:"server_type"`
	Error           string    `json:"error"`
	Severity        string    `json:"severity"`
	RiskScore       uint8     `json:"risk_score"`
}

func (r *ClickHouseRepo) GetPipelineTraces(ctx context.Context) ([]PipelineTrace, error) {
	// First the newest 50 events are selected with only the log_id column; the wide columns (raw_payload, sql_query) are read only for these rows.
	// Sorting the whole table with UNION ALL takes minutes on tens of millions of rows.
	query := `
		SELECT * FROM (
			(SELECT log_id, received_at as event_time, log_source, raw_payload, query_category, affected_tables, affected_columns, sql_hash, sql_query, server_type, error, severity, risk_score
			FROM global_db_activity_logs
			WHERE log_id IN (SELECT log_id FROM global_db_activity_logs ORDER BY received_at DESC LIMIT 50)
			ORDER BY received_at DESC
			LIMIT 50)
			UNION ALL
			(SELECT log_id, event_time, source as log_source, raw_payload, 'UNPARSED' as query_category, [] as affected_tables, [] as affected_columns, '' as sql_hash, '' as sql_query, '' as server_type, '' as error, '' as severity, toUInt8(0) as risk_score
			FROM unparsed_logs_queue
			ORDER BY event_time DESC
			LIMIT 50)
		)
		ORDER BY event_time DESC
		LIMIT 50
	`
	rows, err := r.Conn.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("trace query failed: %w", err)
	}
	defer rows.Close()

	traces := make([]PipelineTrace, 0)
	for rows.Next() {
		var t PipelineTrace
		if err := rows.Scan(&t.LogID, &t.EventTime, &t.LogSource, &t.RawPayload, &t.QueryCategory, &t.AffectedTables, &t.AffectedColumns, &t.SQLHash, &t.SQLStatement, &t.ServerType, &t.Error, &t.Severity, &t.RiskScore); err != nil {
			return nil, err
		}
		traces = append(traces, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return traces, nil
}

// clickhouseCompression selects the connection compression. The default is ZSTD (it shrinks the
// transfer on slow/remote networks); for a worker running on the same host/network as ClickHouse
// CLICKHOUSE_COMPRESSION=lz4 (reduces CPU by ~9%) or none is recommended.
func clickhouseCompression() *clickhouse.Compression {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CLICKHOUSE_COMPRESSION"))) {
	case "lz4":
		return &clickhouse.Compression{Method: clickhouse.CompressionLZ4}
	case "none", "off":
		return &clickhouse.Compression{Method: clickhouse.CompressionNone}
	default:
		return &clickhouse.Compression{Method: clickhouse.CompressionZSTD, Level: 3}
	}
}

// dbSQLWindowCountSQL: the DB_SQL events of exactly the window. The window is a WHERE on the sorting key (sql_timestamp), so only the window's
// part of the table is read; the figure is the same as the former whole-table uniqExactIf(..., request_type = 'DB_SQL' AND <window>).
func dbSQLWindowCountSQL(w HomeWindow) string {
	return "SELECT uniqExactIf(log_id, request_type = 'DB_SQL') FROM global_db_activity_logs WHERE " + w.ExactCond()
}

const dbSQLAllTimeCountSQL = "SELECT uniqExactIf(log_id, request_type = 'DB_SQL') FROM global_db_activity_logs"

func (r *ClickHouseRepo) cachedSQLTotal(now time.Time) (uint64, bool) {
	r.dashCacheMu.RLock()
	defer r.dashCacheMu.RUnlock()
	return r.sqlTotal, !r.sqlTotalAt.IsZero() && now.Sub(r.sqlTotalAt) <= sqlTotalTTL
}

func (r *ClickHouseRepo) setSQLTotal(v uint64, now time.Time) {
	r.dashCacheMu.Lock()
	defer r.dashCacheMu.Unlock()
	r.sqlTotal, r.sqlTotalAt = v, now
}

// countDBSQLWin: the exact window (HomeWindow) version of countDBSQL: the window count by sql_timestamp with exact window bounds.
// The all-time figure (API field total_queries_all_time) is read at most once per sqlTotalTTL (see there); a failed read keeps 0 as before.
func (r *ClickHouseRepo) countDBSQLWin(ctx context.Context, w HomeWindow) (all, win uint64) {
	now := time.Now()
	all, ok := r.cachedSQLTotal(now)
	if !ok {
		if err := r.Conn.QueryRow(ctx, dbSQLAllTimeCountSQL).Scan(&all); err == nil {
			r.setSQLTotal(all, now)
		}
	}
	if w.All {
		return all, all
	}
	// A window longer than 1 year is not counted from the raw rows (the caller takes the summary's SQL count).
	if LongWindow(ctx) {
		return all, 0
	}
	_ = r.Conn.QueryRow(ctx, dbSQLWindowCountSQL(w)).Scan(&win)
	return all, win
}

// countDBSQL: the number of unique events with request_type = DB_SQL (all time and the last `hours` hours).
func (r *ClickHouseRepo) countDBSQL(ctx context.Context, hours int, allTime bool) (all, win uint64) {
	q := "SELECT uniqExactIf(log_id, request_type = 'DB_SQL'), 0 FROM global_db_activity_logs"
	if !allTime {
		q = fmt.Sprintf("SELECT uniqExactIf(log_id, request_type = 'DB_SQL'), uniqExactIf(log_id, request_type = 'DB_SQL' AND sql_timestamp >= %s%s) FROM global_db_activity_logs", windowStartSQL(ctx, hours), upperSQL(ctx, "sql_timestamp"))
	}
	_ = r.Conn.QueryRow(ctx, q).Scan(&all, &win)
	return all, win
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

// Home page consistency (real ClickHouse): the rows of the lists do not exceed the event total above, the live/archive share and the heat map
// type come from the source prefix, the security posture and SQL breakdown are computed from the window's pre-aggregated totals, not from the last 50 events.
func TestHomeOverviewPostureAndLiveSplit(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, []testEvent{
		// live stream (Kafka) - half an hour ago; ingested 2 min ago (summaries do not take rows newer than dashSafetyMs, the Mac clock is ahead of CH)
		{tsAgo: 30 * time.Minute, receivedAgo: 2 * time.Minute, source: "kafka:raw-db-logs", user: "app", db: "crm", verb: "SELECT", sql: "SELECT * FROM customers WHERE id = 1"},
		// events restored from the archive
		{tsAgo: 3 * time.Hour, source: "restore:col1", user: "admin", db: "crm", verb: "DROP", sql: "DROP TABLE customers"},
		{tsAgo: 3 * time.Hour, source: "restore:col1", user: "admin", db: "crm", verb: "GRANT", sql: "GRANT SELECT ON customers TO bob"},
		{tsAgo: 3 * time.Hour, reqType: "SESSION_CONNECT", source: "restore:col1", user: "admin", db: "crm"},
		{tsAgo: 3 * time.Hour, reqType: "SESSION_CONNECT", source: "restore:col1", user: "admin", db: "crm"},
		{tsAgo: 3 * time.Hour, reqType: "POLICY_VIOLATION", source: "restore:col1", user: "admin", db: "crm", rule: "r1", severity: "3"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}

	// 1) Overview: event total (all types) >= every list row; the SQL count is separate.
	gm.Repo.InvalidateDashCache()
	ov, err := gm.Repo.GetDashboardOverview(ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	if ov.TotalEventsWindow != 6 || ov.TotalQueriesWindow != 3 {
		t.Fatalf("events=%d sql=%d, want 6 and 3", ov.TotalEventsWindow, ov.TotalQueriesWindow)
	}
	if ov.LiveEventsWindow != 1 || ov.ArchiveEventsWindow != 5 {
		t.Fatalf("live=%d archive=%d, want 1 and 5", ov.LiveEventsWindow, ov.ArchiveEventsWindow)
	}
	for _, l := range [][]uint64{counts(ov.TopDevices), counts(ov.TopUsers), counts(ov.TopDBs)} {
		for _, c := range l {
			if c > ov.TotalEventsWindow {
				t.Fatalf("a breakdown row (%d) exceeds the event total (%d): %+v", c, ov.TotalEventsWindow, ov)
			}
		}
	}

	// 2) Heat map: live and archive are separate types.
	points, err := gm.Repo.GetHeatmap(ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string]uint64{}
	for _, p := range points {
		byKind[p.Kind] += p.Count
	}
	if byKind["live"] != 1 || byKind["archive"] != 5 {
		t.Fatalf("heatmap kinds %v, want live=1 archive=5", byKind)
	}

	// 3) Security posture and SQL breakdown: the window's real total.
	rec := httptest.NewRecorder()
	gm.HomePostureHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/analytics/home-posture?hours=24", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("posture: %d %s", rec.Code, rec.Body.String())
	}
	var p homePosture
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if p.SQLEvents != 3 || p.Critical != 1 || p.Watched != 1 || p.Normal != 1 || p.PolicyAlerts != 1 || p.Status != "critical" {
		t.Fatalf("posture %+v, want sql=3 critical=1 (DROP) watched=1 (GRANT) normal=1 alerts=1", p)
	}
	cls := map[string]uint64{}
	var sum uint64
	for _, c := range p.Classes {
		cls[c.Class] = c.Count
		sum += c.Count
	}
	if cls["SELECT"] != 1 || cls["DDL"] != 1 || cls["DCL"] != 1 || sum > ov.TotalQueriesWindow {
		t.Fatalf("classes %v (sum %d), want SELECT/DDL/DCL = 1 each and sum ≤ %d", cls, sum, ov.TotalQueriesWindow)
	}

	// 4) Live stream: Kafka brought an event half an hour ago -> defined and not silent.
	gm.Repo.InvalidateDashCache()
	st, err := gm.Repo.GetLiveFeedStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Configured || st.Silent || len(st.Sources) != 1 || st.Sources[0].Source != "kafka:raw-db-logs" {
		t.Fatalf("live feed %+v, want one configured, non-silent Kafka source", st)
	}
	if st.LastArchive == nil {
		t.Fatal("the newest archive event time must be reported")
	}
}

// On an installation that uses only the archive, the live source is not "defined" (no warning); a live stream silent for more than a day is silent.
func TestLiveFeedStatusArchiveOnlyAndSilent(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, []testEvent{{tsAgo: 2 * time.Hour, source: "restore:col1", user: "admin", verb: "SELECT", sql: "SELECT 1"}})
	st, err := gm.Repo.GetLiveFeedStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Configured || st.Silent {
		t.Fatalf("archive-only install: %+v, want not configured", st)
	}

	insertEvents(t, conn, []testEvent{{tsAgo: 30 * time.Hour, receivedAgo: 30 * time.Hour, source: "kafka:raw-db-logs", user: "app", verb: "SELECT", sql: "SELECT 2"}})
	gm.Repo.InvalidateDashCache()
	if st, err = gm.Repo.GetLiveFeedStatus(ctx); err != nil {
		t.Fatal(err)
	}
	if !st.Configured || !st.Silent || st.SilentMinutes < 29*60 {
		t.Fatalf("Kafka silent for 30h: %+v, want configured and silent", st)
	}
}

func counts(l []db.TopCount) []uint64 {
	out := make([]uint64, 0, len(l))
	for _, x := range l {
		out = append(out, x.Count)
	}
	return out
}

// Home page single window: when the window starts mid-hour ("last 24 hours" at 07:30) the totals, lists, unique counts and SQL command breakdown count the SAME event
// set. Previously the totals were read from 5-minute buckets, the lists/uniques/breakdown from the first FULL hour (lab: Databases 4 / 5, master 22 / 27,
// SQL 159 / 166). An event before the window start (in the same hour bucket) is not counted.
func TestHomeOverviewListsUniquesAndBreakdownUseTheHeadlineWindow(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Hour).Add(33*time.Minute + 20*time.Second) // mid-hour, does not fit a 5-minute bucket either
	at := func(d time.Duration) string { return start.Add(d).Format("2006-01-02 15:04:05") }
	insertEvents(t, conn, []testEvent{
		{ts: at(-10 * time.Minute), user: "old", db: "dbold", ip: "10.9.9.9", verb: "SELECT", sql: "SELECT 1", source: "kafka:a"},    // before the window, same hour
		{ts: at(-1 * time.Second), user: "old", db: "dbold", ip: "10.9.9.9", verb: "SELECT", sql: "SELECT 2", source: "kafka:a"},     // 1 s before the start
		{ts: at(10 * time.Minute), user: "lead", db: "dblead", ip: "10.1.1.1", verb: "SELECT", sql: "SELECT 3", source: "kafka:a"},   // leading partial hour
		{ts: at(11 * time.Minute), user: "lead", db: "dblead", ip: "10.1.1.1", verb: "DROP", sql: "DROP TABLE x", source: "kafka:a"}, // leading partial hour, DDL
		{ts: at(90 * time.Minute), user: "full", db: "dbfull", ip: "10.2.2.2", verb: "SELECT", sql: "SELECT 4", source: "kafka:b"},   // tam saat
		{ts: at(91 * time.Minute), user: "lead", db: "dbfull", ip: "10.2.2.2", verb: "SELECT", sql: "SELECT 5", source: "kafka:b"},   // tam saat
		{ts: at(92 * time.Minute), user: "lead", db: "dbfull", ip: "10.2.2.2", reqType: "SESSION_CONNECT", source: "kafka:b"},        // oturum: toplamda var, SQL'de yok
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	gm.Repo.InvalidateDashCache()
	wctx, hours := db.WindowFromQuery(ctx, start.Format(time.RFC3339), "", 6)
	ov, err := gm.Repo.GetDashboardOverview(wctx, hours)
	if err != nil {
		t.Fatal(err)
	}
	if ov.TotalEventsWindow != 5 || ov.TotalQueriesWindow != 4 {
		t.Fatalf("başlık: olay %d (5 bekleniyordu), SQL %d (4 bekleniyordu)", ov.TotalEventsWindow, ov.TotalQueriesWindow)
	}
	// Unique counts and lists use the same window as the header: 'old' is outside the window, 'lead' is from the leading partial hour.
	if ov.ActiveUsersCount != 2 || ov.ActiveDBsCount != 2 || ov.ActiveSourcesCount != 2 {
		t.Fatalf("benzersizler: kullanıcı %d db %d kaynak %d (2/2/2 bekleniyordu): %+v", ov.ActiveUsersCount, ov.ActiveDBsCount, ov.ActiveSourcesCount, ov)
	}
	want := func(name string, got []db.TopCount, w map[string]uint64) {
		t.Helper()
		if len(got) != len(w) {
			t.Fatalf("%s: %+v, bekleneni %v", name, got, w)
		}
		var sum uint64
		for _, g := range got {
			if w[g.Name] != g.Count {
				t.Fatalf("%s: %q = %d, bekleneni %d (%+v)", name, g.Name, g.Count, w[g.Name], got)
			}
			sum += g.Count
		}
	}
	want("kullanıcılar", ov.TopUsers, map[string]uint64{"lead": 4, "full": 1})
	want("veritabanları", ov.TopDBs, map[string]uint64{"dblead": 2, "dbfull": 3})
	want("kaynaklar", ov.TopDevices, map[string]uint64{"a": 2, "b": 3})
	var devSum uint64
	for _, d := range ov.TopDevices {
		devSum += d.Count
	}
	if devSum != ov.TotalEventsWindow {
		t.Fatalf("kaynak toplamı %d, başlık %d", devSum, ov.TotalEventsWindow)
	}
	// The SQL command breakdown equals the SQL count in the header.
	rec := httptest.NewRecorder()
	gm.HomePostureHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/analytics/home-posture?from="+start.Format(time.RFC3339), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("posture: %d %s", rec.Code, rec.Body.String())
	}
	var p homePosture
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	var sum uint64
	cls := map[string]uint64{}
	for _, c := range p.Classes {
		sum += c.Count
		cls[c.Class] = c.Count
	}
	if p.SQLEvents != ov.TotalQueriesWindow || sum != ov.TotalQueriesWindow || cls["SELECT"] != 3 || cls["DDL"] != 1 {
		t.Fatalf("kırılım %v (toplam %d, SQLEvents %d) başlıktaki SQL sayısı %d ile tutmuyor", cls, sum, p.SQLEvents, ov.TotalQueriesWindow)
	}
}

// Honest counts: the 24-hour window is exact and unmarked; the totals and lists of a longer window come from HyperLogLog sketch states, and the response
// reports this with `approximate: true` and a relative error bound (the UI shows "~"). A custom closed range is also marked by its length.
func TestHomeOverviewReportsApproximateForLongWindows(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, []testEvent{
		{tsAgo: 30 * time.Minute, receivedAgo: 2 * time.Minute, source: "kafka:a", user: "u", db: "d", verb: "SELECT", sql: "SELECT 1"},
		{tsAgo: 50 * time.Hour, source: "kafka:a", user: "u", db: "d", verb: "SELECT", sql: "SELECT 2"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	get := func(wctx context.Context, hours int) *db.DashboardOverview {
		t.Helper()
		gm.Repo.InvalidateDashCache()
		ov, err := gm.Repo.GetDashboardOverview(wctx, hours)
		if err != nil {
			t.Fatal(err)
		}
		return ov
	}
	if ov := get(ctx, 24); ov.Approximate || ov.ApproxRelError != 0 {
		t.Fatalf("24 h must be exact and unmarked: %+v", ov)
	}
	for _, h := range []int{168, 720, 8760} {
		ov := get(ctx, h)
		if !ov.Approximate || ov.ApproxRelError != 0.005 {
			t.Fatalf("%d h must be marked approximate (±0.5%%): approximate=%v err=%v", h, ov.Approximate, ov.ApproxRelError)
		}
	}
	// Custom closed range: a 2-hour range is exact, a 3-day range is approximate.
	short, hs := db.WindowFromQuery(ctx, time.Now().UTC().Add(-3*time.Hour).Format(time.RFC3339), time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), 24)
	if ov := get(short, hs); ov.Approximate {
		t.Fatalf("a 2 h custom range must be unmarked: %+v", ov)
	}
	long, hl := db.WindowFromQuery(ctx, time.Now().UTC().Add(-72*time.Hour).Format(time.RFC3339), time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), 72)
	if ov := get(long, hl); !ov.Approximate {
		t.Fatalf("a 71 h custom range must be marked approximate: %+v", ov)
	}
	// JSON contract: the keys are always present (including false).
	b, _ := json.Marshal(get(ctx, 24))
	if !strings.Contains(string(b), `"approximate":false`) {
		t.Fatalf("approximate must always be serialised: %s", b)
	}
}

// The "All" window (dimension detail) is exact: row counts are distinct events (a duplicate row with the same log_id is not counted twice) and the window total
// comes from the same set as the rows (not a HyperLogLog total): the percentages agree with the row total.
func TestDimensionDetailIsExactAndCountsUniqueEvents(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, []testEvent{
		{tsAgo: 30 * time.Minute, receivedAgo: 2 * time.Minute, source: "kafka:a", user: "alice", db: "d", verb: "SELECT", sql: "SELECT 1"},
		{tsAgo: 31 * time.Minute, receivedAgo: 2 * time.Minute, source: "kafka:a", user: "alice", db: "d", verb: "SELECT", sql: "SELECT 2"},
		{tsAgo: 32 * time.Minute, receivedAgo: 2 * time.Minute, source: "kafka:a", user: "bob", db: "d", verb: "SELECT", sql: "SELECT 3"},
	})
	// The same event was received again: a second row with the same log_id (two rows are visible before the ReplacingMergeTree merge).
	if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs SELECT * FROM global_db_activity_logs WHERE db_user = 'alice' AND sql_query = 'SELECT 1'`); err != nil {
		t.Fatal(err)
	}
	res, err := gm.Repo.GetDashboardDimension(ctx, "users", 24, 1, 100, "", true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]uint64{}
	var sum uint64
	for _, it := range res.Items {
		got[it.Name] = it.Count
		sum += it.Count
	}
	if got["alice"] != 2 || got["bob"] != 1 {
		t.Fatalf("unique events per user: %v (alice 2, bob 1 expected)", got)
	}
	if res.WindowTotalQueries != 3 || sum != res.WindowTotalQueries {
		t.Fatalf("window total %d, row sum %d, want 3 and 3", res.WindowTotalQueries, sum)
	}
}

// 2.0.140 small9 E (lab F6): the 5-minute counts of the summary are uniqCombined64 states, exact only below 4096 ids; a bulk-load bucket is approximate and the
// 30-day total of the Home overview was 52 events below the real count (24 h and 7 d contain no such bucket). The overview counts those buckets exactly.
func TestHomeOverviewTotalIsExactWithBulkLoadBuckets(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	// 30 000 events of one source in ONE 5-minute bucket three days ago, 3 000 of another in a second bucket (below the exact limit) and a few ordinary ones.
	bucket := time.Now().UTC().Add(-72 * time.Hour).Truncate(5 * time.Minute)
	ins := func(source string, n int, at time.Time) {
		t.Helper()
		if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, verb, sql_query, db_name, succeeded, event_count, source, session_id)
			SELECT generateUUIDv4(), now64(3) - toIntervalSecond(600), toDateTime(?) + intDiv(number, ?), 'DB_SQL', 'u', 'SELECT', 'SELECT 1', 'd', 'TRUE', 1, ?, 's'
			FROM numbers(?)`, at.Format("2006-01-02 15:04:05"), uint64(n/280+1), source, uint64(n)); err != nil {
			t.Fatal(err)
		}
	}
	ins("restore:bulk", 30000, bucket)
	ins("kafka:raw-db-logs", 3000, bucket.Add(10*time.Minute))
	insertEvents(t, conn, []testEvent{{tsAgo: 5 * time.Hour, source: "kafka:raw-db-logs", user: "app", verb: "SELECT", sql: "SELECT 1"}, {tsAgo: 6 * time.Hour, source: "kafka:raw-db-logs", user: "app", verb: "SELECT", sql: "SELECT 2"}})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	var exact uint64
	if err := conn.QueryRow(ctx, "SELECT uniqExact(log_id) FROM global_db_activity_logs").Scan(&exact); err != nil {
		t.Fatal(err)
	}
	var summed uint64
	if err := conn.QueryRow(ctx, "SELECT sum(cnt) FROM activity_stats_v2").Scan(&summed); err != nil {
		t.Fatal(err)
	}
	t.Logf("rows %d, summed states %d", exact, summed)
	if summed == exact {
		t.Skip("the summed states happened to be exact in this run; nothing to prove")
	}
	gm.Repo.InvalidateDashCache()
	ov, err := gm.Repo.GetDashboardOverview(ctx, 720)
	if err != nil {
		t.Fatal(err)
	}
	if ov.TotalEventsWindow != exact {
		t.Fatalf("30-day total %d, real count %d (summed states %d)", ov.TotalEventsWindow, exact, summed)
	}
	var byDevice uint64
	for _, d := range ov.TopDevices {
		byDevice += d.Count
	}
	if byDevice != exact || ov.LiveEventsWindow+ov.ArchiveEventsWindow != exact {
		t.Fatalf("sources %d, live %d + archive %d, want %d", byDevice, ov.LiveEventsWindow, ov.ArchiveEventsWindow, exact)
	}
	if ov.TopDevices[0].Name != "bulk" || ov.TopDevices[0].Count != 30000 {
		t.Fatalf("top device %+v", ov.TopDevices[0])
	}
}

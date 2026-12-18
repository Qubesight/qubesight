// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// 2.0.140 WP2/WP3 live tests: a real ClickHouse + PostgreSQL + MinIO with Object Lock (cannot be skipped with QUBESIGHT_REQUIRE_WORM_TESTS=1, see newColdEnv).

// coldArchivedMonth: transfers three old rows, merges them into the daily file, verifies and drops the month from the hot tier: the month is only in the archive.
func coldArchivedMonth(t *testing.T) (e coldEnv, old time.Time, part string) {
	t.Helper()
	month := time.Now().UTC().AddDate(0, -3, 0)
	old = time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e = newColdEnv(t, old.Add(72*time.Hour))
	// A background merge between Verify and the drop check makes the day stale (see TestColdPreDropRefusesWhenTheStoreIsNotLiveVerified).
	e.stopMerges(t)
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM B", old, old.Add(time.Minute))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM C", old.Add(time.Second), old.Add(2*time.Minute))
	e.insert(t, uuid.NewString(), "filebeat", "MongoDB", "M", "db.x.find({})", old.Add(20*time.Minute), old.Add(25*time.Minute))
	// Part modification times have one-second resolution and must be strictly before the verified time: leave a second between insert and Verify.
	time.Sleep(1100 * time.Millisecond)
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_days WHERE retain_until IS NOT NULL`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("günlük dosya kaydı: %d %v", n, err)
	}
	part = old.Format("200601")
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part); !ok {
		t.Fatalf("ay düşürülebilmeli: %s", why)
	}
	if err := e.gm.Repo.Conn.Exec(e.ctx, "ALTER TABLE global_db_activity_logs DROP PARTITION ?", part); err != nil {
		t.Fatal(err)
	}
	e.s.NoteHotDrop(e.ctx, part)
	return e, old, part
}

// blackHoleEndpoint: a local listener that accepts the connection but never answers (like dropped packets).
func blackHoleEndpoint(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		l.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	return l.Addr().String()
}

func closedPortEndpoint(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := l.Addr().String()
	l.Close()
	return a
}

// pointStoreAt: turns the setting to another endpoint with the same bucket/keys (the archive record stays the same in PostgreSQL).
func (e coldEnv) pointStoreAt(t *testing.T, endpoint string) {
	t.Helper()
	c := e.cfg
	c.Endpoint, c.Secure = endpoint, false
	if err := e.s.save(e.ctx, c, false); err != nil {
		t.Fatal(err)
	}
	InvalidateReportExecCache()
}

func (e coldEnv) runReport(t *testing.T, from, to time.Time) (map[string]any, time.Duration) {
	t.Helper()
	if e.gm.ReportCatalog == nil {
		e.gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: e.gm.DB}, "")
		if err := e.gm.ReportCatalog.EnsureAuditTemplates(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
		"from_date": from.UTC().Format("2006-01-02T15:04:05.000Z"), "to_date": to.UTC().Format("2006-01-02T15:04:05.000Z"),
		"fetch_size": 50, "index_from": 1, "parameters": map[string]any{"request_type": sqlOnly}, "sort_column": "time", "sort_order": "DESC"})
	w := httptest.NewRecorder()
	t0 := time.Now()
	e.gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
	d := time.Since(t0)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("rapor: %v %s", err, w.Body.String())
	}
	return out, d
}

func archProcs(t *testing.T, e coldEnv) uint64 {
	t.Helper()
	var n uint64
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, "SELECT count() FROM system.processes WHERE query_id LIKE 'qs-arch-%' AND query LIKE concat('%s3', '(%') AND query NOT LIKE '%system.processes%'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// While the store is unreachable (closed port, unresolvable name, a listener that does not answer) a report that asks for archive days answers in under 3 s with LIVE data and source.partial +
// archive_unreachable; no archive (s3) statement goes to the server. When the store returns the archive is read again.
func TestColdArchiveUnreachableReportAnswersFastWithPartialSource(t *testing.T) {
	e, old, _ := coldArchivedMonth(t)
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "LIVE", "SELECT 1", time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(-time.Hour))
	from, to := old.AddDate(0, 0, -1), time.Now().UTC().Add(time.Hour)

	// Baseline: the store is reachable, the archive is read (3 archive + 1 live row).
	res, _ := e.runReport(t, from, to)
	src, _ := res["source"].(map[string]any)
	if src == nil || src["archive_read"] != true || src["partial"] != nil || len(res["data"].([]any)) != 4 {
		t.Fatalf("temel: arşiv okunmalı, kısmi değil, 4 satır: %v", res)
	}

	cases := []struct {
		name, ep string
		reason   string
		minTime  time.Duration
	}{
		{"kapalı port", closedPortEndpoint(t), coldtier.ReasonRefused, 0},
		{"çözülmeyen ad", "qs-no-such-host.invalid:9000", coldtier.ReasonDNS, 0},
		{"yanıt vermeyen dinleyici", blackHoleEndpoint(t), coldtier.ReasonTimeout, 1500 * time.Millisecond},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e.s.reach = reachGate{} // every state starts with a clean gate
			e.pointStoreAt(t, c.ep)
			res, took := e.runReport(t, from, to)
			if took > 3*time.Second {
				t.Fatalf("rapor 3 sn'den kısa sürede yanıt vermeli: %s", took)
			}
			if c.minTime > 0 && took < c.minTime {
				t.Fatalf("yanıt vermeyen dinleyicide yoklama zaman aşımı beklenir (~2 sn): %s", took)
			}
			src, _ := res["source"].(map[string]any)
			if src == nil || src["partial"] != true || src["archive_read"] != false {
				t.Fatalf("source kısmi olmalı: %v", res["source"])
			}
			au, _ := src["archive_unreachable"].(map[string]any)
			if au == nil || au["reason"] != c.reason || au["endpoint"] != c.ep || au["days_unread"].(float64) < 1 || au["text"] == "" || au["text_en"] == "" {
				t.Fatalf("archive_unreachable: %v", au)
			}
			if !strings.HasPrefix(au["text"].(string), "Arşive ulaşılamıyor (") || !strings.Contains(au["text_en"].(string), "The archive is unreachable (") {
				t.Fatalf("metin: %v", au)
			}
			if rows := res["data"].([]any); len(rows) != 1 {
				t.Fatalf("yalnız canlı satır görünmeli: %d", len(rows))
			}
			if n := archProcs(t, e); n != 0 {
				t.Fatalf("sunucuya arşiv ifadesi gitmemeli: %d", n)
			}
			// Node record: which node cannot see is persistent. Wait for THIS state's confirming probe to be written (Confirmed + this endpoint), not merely for "some unreachable record":
			// the first failure schedules a second, confirming probe (time.AfterFunc, reachConfirmIn) that cannot be cancelled and runs with the config of the state that started it. If the next
			// state reset the gate before it fired, that late probe would re-key the fresh gate to the OLD endpoint and write a stale record (and the persist throttle would then swallow this
			// state's first write). Waiting until the confirmation has landed leaves no timer pending when the next state starts.
			waitUntilReach := time.Now().Add(10 * time.Second)
			var nodes []coldReach
			for time.Now().Before(waitUntilReach) {
				if nodes = e.s.reachNodes(e.ctx); len(nodes) == 1 && !nodes[0].Reachable && nodes[0].Confirmed && nodes[0].Endpoint == c.ep {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if len(nodes) != 1 || nodes[0].Reachable || nodes[0].Reason != c.reason || nodes[0].Endpoint != c.ep {
				t.Fatalf("düğüm başına kayıt: %+v", nodes)
			}
		})
	}

	// When the store returns the archive is read again (the gate opens with one success).
	e.s.reach = reachGate{}
	if err := e.s.save(e.ctx, e.cfg, false); err != nil {
		t.Fatal(err)
	}
	InvalidateReportExecCache()
	res, _ = e.runReport(t, from, to)
	src, _ = res["source"].(map[string]any)
	if src["archive_read"] != true || src["partial"] != nil || len(res["data"].([]any)) != 4 {
		t.Fatalf("depo dönünce arşiv okunmalı: %v", res["source"])
	}
}

// When the gate closes the archive statements running in ClickHouse (including those with an unlimited context) are killed immediately; while the gate is closed no new statement goes at all; no statement that exceeded its budget remains.
// QS_SOAK_SECONDS (default 20): for as long as it stays closed a new archive statement is tried every 10 s and at the end it is verified that there is no qs-arch-* statement on the server that exceeded its budget
// (run with 120 for the record).
func TestColdGateDownKillsRunningArchiveStatementsAndNoneOutliveTheirBudget(t *testing.T) {
	e := newColdEnv(t, time.Now())
	conn := chmem.Wrap(e.gm.Repo.Conn)
	e.gm.Repo.Conn = conn
	e.s.installArchiveGate()
	if killed := chmem.KillArchive(e.ctx, conn, "", 120*time.Second); killed.Remaining != 0 {
		t.Fatalf("önceki ifadeler temizlenemedi: %+v", killed)
	}
	t.Cleanup(func() { chmem.KillArchive(context.Background(), conn, "", 120*time.Second) })
	const dead = "SELECT count() FROM s3('http://localhost:1/qubesight-worm/d=1/x.parquet','a','b','Parquet','x String')"
	errs := make(chan error, 3)
	for _, budget := range []time.Duration{20 * time.Second, 60 * time.Second, 0} { // 0: unlimited context (the guard gives 15 min)
		go func(b time.Duration) {
			ctx := context.Background()
			if b > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, b)
				defer cancel()
			}
			var n uint64
			errs <- conn.QueryRow(ctx, dead).Scan(&n)
		}(budget)
	}
	waitFor := func(what string, d time.Duration, cond func() bool) {
		t.Helper()
		for dl := time.Now().Add(d); time.Now().Before(dl); time.Sleep(100 * time.Millisecond) {
			if cond() {
				return
			}
		}
		t.Fatalf("zaman aşımı: %s", what)
	}
	waitFor("üç ifade sunucuda", 5*time.Second, func() bool { return archProcs(t, e) == 3 })
	time.Sleep(1500 * time.Millisecond) // let them enter the retry loop

	// The real kill path (no test hook): two failures = the gate closes, reachOnDown sends KILL.
	probeFail := func(context.Context, coldtier.Config) coldtier.Health {
		return coldtier.Health{Reason: coldtier.ReasonTimeout, Detail: "blackhole"}
	}
	e.s.reach.probe = probeFail
	t0 := time.Now()
	e.s.reachCheck(e.ctx, e.cfg, true)
	waitFor("onaylı kapalı", 3*time.Second, func() bool { d, ok := e.s.reachCached(); return ok && d.Confirmed })
	waitFor("ifadeler kayboldu", 30*time.Second, func() bool { return archProcs(t, e) == 0 })
	t.Logf("kapı kapandıktan sonra ifadelerin kaybolması: %s (kapı kararından itibaren)", time.Since(t0).Round(100*time.Millisecond))
	for i := 0; i < 3; i++ {
		if err := <-errs; err == nil {
			t.Fatal("öldürülen ifade hata vermeli")
		}
	}

	// While closed NO new archive statement is sent; it is tried every 10 s for the duration of the soak.
	soak := 20
	if v, err := strconv.Atoi(os.Getenv("QS_SOAK_SECONDS")); err == nil && v > 0 {
		soak = v
	}
	end := time.Now().Add(time.Duration(soak) * time.Second)
	for time.Now().Before(end) {
		var n uint64
		if err := conn.QueryRow(e.ctx, dead).Scan(&n); err == nil || !strings.Contains(err.Error(), "arşive ulaşılamıyor") {
			t.Fatalf("kapalıyken ifade gönderilmemeli: %v", err)
		}
		if n := archProcs(t, e); n != 0 {
			t.Fatalf("sunucuda qs-arch-* ifadesi var: %d", n)
		}
		time.Sleep(min(10*time.Second, time.Until(end)))
	}
	// Sweeper: no statement that exceeded its budget remains (for the duration of the soak while it stayed closed).
	if n, err := chmem.SweepArchive(e.ctx, conn); err != nil || n != 0 {
		t.Fatalf("süpürge: %d %v", n, err)
	}
}

// Runner eligibility: the process that CAN SEE the store takes the round; a process that cannot see it does not take the round and records the reason ("waiting: archive unreachable") (in today's placement node 2 waits with the right reason).
// When the process that sees it goes away/the one that cannot see it sees it, the job changes hands.
func TestColdRunnerMovesToTheProcessThatCanReachTheStore(t *testing.T) {
	e := newColdEnv(t, time.Now())
	now := time.Now().UTC()
	sNode2 := coldTestRunner(e.gm, runnerWorker, "node-2", "bbbbbbbbbbbb", "2.0.140", &now)
	sNode1 := coldTestRunner(e.gm, runnerWorker, "node-1", "aaaaaaaaaaaa", "2.0.140", &now)
	sNode2.node, sNode1.node = "node-2", "node-1"
	sNode2.reach.probe = func(context.Context, coldtier.Config) coldtier.Health { // node-2: the name "minio" does not resolve
		return coldtier.Health{Reason: coldtier.ReasonDNS, Detail: "lookup minio: no such host"}
	}
	var lv2, lv1 time.Time
	// node-2 tries first: it cannot see, it does not take the round.
	sNode2.runOnce(e.ctx, &lv2)
	time.Sleep(400 * time.Millisecond) // onaylayan ikinci yoklama
	sNode2.runOnce(e.ctx, &lv2)
	if !sNode2.standby {
		t.Fatal("depoyu göremeyen süreç beklemede olmalı")
	}
	// node-1 sees: it takes the round.
	sNode1.runOnce(e.ctx, &lv1)
	view, _ := sNode1.runnersView(e.ctx)
	r1, _ := coldRunnerByHost(view, "aaaaaaaaaaaa")
	r2, _ := coldRunnerByHost(view, "bbbbbbbbbbbb")
	if r1.LastRunAt.IsZero() || !r1.Active {
		t.Fatalf("depoyu gören süreç turu yürütmeli: %+v", r1)
	}
	if !r2.LastRunAt.IsZero() || r2.Waiting != coldWaitingArchive || r2.WaitingReason != coldtier.ReasonDNS || r2.WaitingSince.IsZero() {
		t.Fatalf("göremeyen süreç turu almamalı ve nedenini kaydetmeli: %+v", r2)
	}
	var st ColdTierStatus
	sNode1.fillRunners(e.ctx, &st)
	if st.RunnerInfo.Node != "node-1" {
		t.Fatalf("yürüten node-1: %+v", st.RunnerInfo)
	}
	// node-1's store is cut off (two failures): when node-2's store becomes visible the job passes to it.
	sNode1.reach.probe = func(context.Context, coldtier.Config) coldtier.Health {
		return coldtier.Health{Reason: coldtier.ReasonRefused}
	}
	sNode1.reach.mu.Lock()
	sNode1.reach.lastAt = time.Now().Add(-time.Hour)
	sNode1.reach.mu.Unlock()
	sNode2.reach.probe = func(context.Context, coldtier.Config) coldtier.Health { return coldtier.Health{OK: true} }
	sNode2.reach.mu.Lock()
	sNode2.reach.lastAt = time.Now().Add(-time.Hour)
	sNode2.reach.mu.Unlock()
	now = now.Add(2 * time.Minute)
	sNode1.runOnce(e.ctx, &lv1)
	time.Sleep(400 * time.Millisecond)
	sNode1.runOnce(e.ctx, &lv1)
	sNode2.runOnce(e.ctx, &lv2)
	view, _ = sNode2.runnersView(e.ctx)
	r1, _ = coldRunnerByHost(view, "aaaaaaaaaaaa")
	r2, _ = coldRunnerByHost(view, "bbbbbbbbbbbb")
	if r2.Waiting != "" || !r2.Active || r2.LastRunAt.Before(r1.LastRunAt) {
		t.Fatalf("iş node-2'ye geçmeli: r2=%+v r1=%+v", r2, r1)
	}
	if r1.Waiting != coldWaitingArchive || r1.WaitingReason != coldtier.ReasonRefused {
		t.Fatalf("node-1 artık bekliyor: %+v", r1)
	}
}

// WP3: immediately before the DROP the store must be reachable RIGHT NOW and every daily object of the month must be visible in the store at its pinned version, with a lock ending in the future; otherwise it is not dropped.
// In the old code (only the PostgreSQL state) "droppable" would be said even when the store was closed.
func TestColdPreDropRefusesWhenTheStoreIsNotLiveVerified(t *testing.T) {
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e := newColdEnv(t, old.Add(72*time.Hour))
	// A background merge of the two parts between Verify and HotDropAllowed moves the part modification time past the verified one, and the day is then (rightly) stale:
	// the test stops merges of its own table (2.0.140 verify2: failed once in a full Community run, 0 of 110 alone).
	e.stopMerges(t) // (with a cleanup that starts merges again: the setting is per table and outlives the test on the shared server)
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM B", old, old.Add(time.Minute))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM C", old.Add(time.Second), old.Add(2*time.Minute))
	time.Sleep(1100 * time.Millisecond) // see coldArchivedMonth
	for i := 0; i < 2; i++ {
		if err := e.s.tick(e.ctx, e.cfg); err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	part := old.Format("200601")
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part); !ok {
		t.Fatalf("PostgreSQL durumu 'düşürülebilir' demeli: %s", why)
	}
	// The store is healthy: the last check passes (the 2.0.138 behaviour is preserved).
	if _, err := e.s.preDropCheckPeers(e.ctx, e.cfg, part); err != nil {
		t.Fatalf("sağlıklı depoda denetim geçmeli: %v", err)
	}
	// The store is closed (a closed port): PostgreSQL still says 'allowed' but it is not dropped.
	down := e.cfg
	down.Endpoint, down.Secure = closedPortEndpoint(t), false
	e.s.reach = reachGate{}
	if ok, why := e.s.hotDropAllowed(e.ctx, down, part, true); !ok {
		t.Fatalf("PostgreSQL kararı depodan bağımsız: %s", why)
	}
	t0 := time.Now()
	_, err := e.s.preDropCheckPeers(e.ctx, down, part)
	if err == nil || !strings.Contains(err.Error(), "arşive şu an ulaşılamıyor: düşürülmedi") || !strings.Contains(errTextEN(err), "the archive is unreachable right now: nothing was dropped") {
		t.Fatalf("depo kapalıyken düşürme reddedilmeli (TR/EN): %v / %q", err, errTextEN(err))
	}
	if time.Since(t0) > 5*time.Second {
		t.Fatalf("ret hızlı olmalı: %s", time.Since(t0))
	}
	// The refusal is not cached for 10 min: it passes immediately when the store returns.
	e.s.reach = reachGate{}
	if _, err := e.s.preDropCheckPeers(e.ctx, e.cfg, part); err != nil {
		t.Fatalf("depo dönünce denetim geçmeli: %v", err)
	}
	// The store is reachable but the pinned version is not in the store: it is not dropped.
	var dv string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT data_version FROM cold_days LIMIT 1`).Scan(&dv); err != nil || dv == "" {
		t.Fatalf("sabitlenen sürüm: %q %v", dv, err)
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_days SET data_version = 'ffffffff-0000-0000-0000-000000000000', data_read_version = ''`); err != nil {
		t.Fatal(err)
	}
	if err := e.s.hotDropStoreLive(e.ctx, e.cfg, part); err == nil || !strings.Contains(err.Error(), "nesne doğrulanamadı") {
		t.Fatalf("sabitlenen sürüm depoda yoksa düşürülmemeli: %v", err)
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_days SET data_version = $1, data_read_version = $1`, dv); err != nil {
		t.Fatal(err)
	}
	if err := e.s.hotDropStoreLive(e.ctx, e.cfg, part); err != nil {
		t.Fatalf("geri konunca geçmeli: %v", err)
	}
	// The lock has expired (clock forward): it is not dropped.
	e.s.now = func() time.Time { return time.Now().UTC().AddDate(20, 0, 0) }
	if err := e.s.hotDropStoreLive(e.ctx, e.cfg, part); err == nil || !strings.Contains(err.Error(), "nesne doğrulanamadı") {
		t.Fatalf("kilidi dolmuş nesne için düşürülmemeli: %v", err)
	}
}

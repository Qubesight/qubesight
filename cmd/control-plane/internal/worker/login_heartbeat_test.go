// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/auditheartbeat"
	"github.com/qubesight/control-plane/internal/dbscan"
	"github.com/qubesight/control-plane/internal/testutil"
)

const lhbOwn = "10.9.0.5"

func lhbReset(t *testing.T, ips ...string) {
	t.Helper()
	hbReset()
	lhbMu.Lock()
	lhbPending, lhbCounts = map[string]time.Time{}, map[string]int64{}
	lhbMu.Unlock()
	prevIPs, prevAt := lhbIPs.Load(), lhbIPsAt.Load()
	SetLoginHeartbeatClientIPs(ips)
	t.Cleanup(func() {
		lhbIPs.Store(prevIPs)
		lhbIPsAt.Store(prevAt)
		lhbMu.Lock()
		lhbPending, lhbCounts = map[string]time.Time{}, map[string]int64{}
		lhbMu.Unlock()
	})
}

// hbKnock: a failed login written by the PostgreSQL server (in its parsed form).
func hbKnock(user, clientIP string, at time.Time) RawLog {
	return RawLog{IsParsed: true, Vendor: "PostgreSQL", Product: "PostgreSQL", ServerType: "POSTGRESQL", ServerIp: "10.0.0.7", Source: "filebeat:pg1", LogSource: "filebeat",
		RequestType: "SESSION_CONNECT", Succeeded: "FALSE", Verb: "FAILED_CONNECT", DbUser: user, ClientIp: clientIP,
		Error:        `28P01: password authentication failed for user "` + user + `"`,
		SqlTimestamp: at.UTC().Format("2006-01-02 15:04:05.000"), ReceivedAt: at.UTC().Format(time.RFC3339Nano)}
}

func TestLoginHeartbeatRecognitionNeedsAllThree(t *testing.T) {
	lhbReset(t, lhbOwn, "2001:db8::5")
	now := time.Now().UTC()
	ok := func(mod func(*RawLog)) bool {
		r := hbKnock("qubesightheartbeat", lhbOwn, now)
		mod(&r)
		return isLoginHeartbeat(&r)
	}
	for name, mod := range map[string]func(*RawLog){
		"plain":            func(*RawLog) {},
		"case-insensitive": func(r *RawLog) { r.DbUser = "QubeSightHeartbeat" },
		"ip with port":     func(r *RawLog) { r.ClientIp = lhbOwn + ":51234" },
		"ipv6":             func(r *RawLog) { r.ClientIp = "2001:db8:0:0::5" },
		"analyzed ip only": func(r *RawLog) { r.ClientIp, r.AnalyzedClientIp = "", lhbOwn },
		"succeeded 0":      func(r *RawLog) { r.Succeeded = "0" },
		"guardium exception": func(r *RawLog) {
			r.RequestType, r.Succeeded, r.Error = "EXCEPTION", "", "LOGIN_FAILED: Login failed for user"
		},
	} {
		if !ok(mod) {
			t.Errorf("%s: kalp atışı tanınmalı", name)
		}
	}
	for name, mod := range map[string]func(*RawLog){
		"wrong client ip":   func(r *RawLog) { r.ClientIp = "203.0.113.9" },
		"no client ip":      func(r *RawLog) { r.ClientIp = "" },
		"other user":        func(r *RawLog) { r.DbUser = "qubesightheartbeat2" },
		"successful login":  func(r *RawLog) { r.Succeeded = "TRUE" },
		"a statement":       func(r *RawLog) { r.RequestType, r.Verb = "DB_SQL", "SELECT" },
		"other exception":   func(r *RawLog) { r.RequestType, r.Succeeded, r.Error = "EXCEPTION", "", "SQL_ERROR: x" },
		"analyzed ip wrong": func(r *RawLog) { r.ClientIp, r.AnalyzedClientIp = "", "203.0.113.9" },
	} {
		if ok(mod) {
			t.Errorf("%s: kalp atışı sayılmamalı", name)
		}
	}
	// If there is no address list nothing is a heartbeat.
	SetLoginHeartbeatClientIPs(nil)
	if ok(func(*RawLog) {}) {
		t.Fatal("liste boşken tanınmamalı")
	}
}

// storedUsers: the values (db_user, client_ip, succeeded, request_type) of the rows written to the fake ClickHouse.
func storedRows(t *testing.T, ch *mockCHConn) []map[string]any {
	t.Helper()
	cols := strings.Split(activityInsertColumns, ",")
	idx := map[string]int{}
	for i, c := range cols {
		idx[strings.TrimSpace(c)] = i
	}
	var out []map[string]any
	if ch.batch == nil {
		return out
	}
	for _, row := range ch.batch.appended {
		m := map[string]any{}
		for _, k := range []string{"db_user", "client_ip", "succeeded", "request_type"} {
			m[k] = row[idx[k]]
		}
		out = append(out, m)
	}
	return out
}

func failedLogins(rows []map[string]any) (all, heartbeatUser int) {
	for _, r := range rows {
		if r["request_type"] == "SESSION_CONNECT" && fmt.Sprint(r["succeeded"]) == "FALSE" {
			all++
			if strings.EqualFold(fmt.Sprint(r["db_user"]), "qubesightheartbeat") {
				heartbeatUser++
			}
		}
	}
	return
}

func TestLoginHeartbeatNotStoredNotedInLoginOnly(t *testing.T) {
	lhbReset(t, lhbOwn)
	prevEn := builtinEnabled.Load()
	builtinEnabled.Store(nil) // without reading the state: default (login_heartbeat on)
	t.Cleanup(func() { builtinEnabled.Store(prevEn) })
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	old := hbNow
	t.Cleanup(func() { hbNow = old })
	at := t0
	hbNow = func() time.Time { return at }
	ctx := context.Background()
	c := builtinCounterFor(BuiltinRuleLoginHeartbeat)
	before := c.total.Load()

	// 1) 100 heartbeats (e.g. a day of 100 intervals): none is written, the last audit record (Last) does not change, Login is noted.
	ch := &mockCHConn{}
	w := &IngestionWorker{chConn: ch}
	var batch []RawLog
	for i := 0; i < 100; i++ {
		batch = append(batch, hbKnock("qubesightheartbeat", lhbOwn, t0.Add(time.Duration(i)*time.Second)))
	}
	if err := w.flushBatch(ctx, batch, nil); err != nil {
		t.Fatal(err)
	}
	if rows := storedRows(t, ch); len(rows) != 0 {
		t.Fatalf("kalp atışı olay olarak yazıldı: %d satır", len(rows))
	}
	if got := c.total.Load() - before; got != 100 {
		t.Fatalf("yerleşik kural sayacı %d (beklenen 100)", got)
	}
	hbMu.Lock()
	_, tracked := hbState["10.0.0.7"]
	hbMu.Unlock()
	if tracked {
		t.Fatal("kalp atışı 'son denetim kaydı' (Last) gözlemine girmemeli (AM7)")
	}
	lhbMu.Lock()
	if lhbCounts["10.0.0.7"] != 100 || !lhbPending["10.0.0.7"].Equal(t0) {
		lhbMu.Unlock()
		t.Fatalf("Login notu: %v %v", lhbCounts, lhbPending)
	}
	lhbMu.Unlock()

	// 2) An attempt with the same name from another address and a real attacker's failed login are written as an ordinary failed login.
	at = t0.Add(time.Minute)
	ch2 := &mockCHConn{}
	w2 := &IngestionWorker{chConn: ch2}
	mixed := []RawLog{hbKnock("qubesightheartbeat", "203.0.113.9", t0.Add(time.Minute)), hbKnock("mallory", "203.0.113.9", t0.Add(time.Minute)),
		hbKnock("qubesightheartbeat", lhbOwn, t0.Add(time.Minute))}
	if err := w2.flushBatch(ctx, mixed, nil); err != nil {
		t.Fatal(err)
	}
	rows := storedRows(t, ch2)
	all, hbUser := failedLogins(rows)
	if len(rows) != 2 || all != 2 || hbUser != 1 {
		t.Fatalf("yazılan satırlar: %+v", rows)
	}
	for _, r := range rows {
		if r["client_ip"] == lhbOwn {
			t.Fatalf("kendi adresimizden gelen kalp atışı yazıldı: %+v", r)
		}
	}
	// Ordinary events advance Last (the source is live).
	hbMu.Lock()
	last := hbState["10.0.0.7"]
	hbMu.Unlock()
	if last == nil || !last.rec.Last.Equal(at) {
		t.Fatalf("olağan olay Last'ı güncellemeli: %+v", last)
	}

	// 3) If the rule is turned off the heartbeat is written as an ordinary failed login; Login is still noted (the record arrived).
	setBuiltinEnabled(t) // all off
	ch3 := &mockCHConn{}
	w3 := &IngestionWorker{chConn: ch3}
	if err := w3.flushBatch(ctx, []RawLog{hbKnock("qubesightheartbeat", lhbOwn, t0.Add(2*time.Minute))}, nil); err != nil {
		t.Fatal(err)
	}
	if rows := storedRows(t, ch3); len(rows) != 1 {
		t.Fatalf("kural kapalıyken yazılmalı: %+v", rows)
	}
	lhbMu.Lock()
	n := lhbCounts["10.0.0.7"]
	lhbMu.Unlock()
	if n != 102 {
		t.Fatalf("kural kapalıyken de not edilmeli: %d", n)
	}
}

func TestFlushLoginHeartbeatsWritesLoginAndTargetCounters(t *testing.T) {
	pg := testutil.Postgres(t)
	lhbReset(t, lhbOwn)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	old := hbNow
	t.Cleanup(func() { hbNow = old })
	hbNow = func() time.Time { return t0 }
	// A pre-existing audit-heartbeat record (Last 1 hour ago).
	prevLast := t0.Add(-time.Hour)
	b, _ := json.Marshal(auditheartbeat.Record{Asset: "10.0.0.7", Last: prevLast})
	if _, err := pg.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, $2::jsonb)`, auditheartbeat.Key("10.0.0.7"), string(b)); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO heartbeat_targets (asset, engine, host, port, enabled, enabled_at, created_by) VALUES ('10.0.0.7', 'postgresql', '10.0.0.7', 5432, TRUE, NOW(), 'admin')`); err != nil {
		t.Fatal(err)
	}
	batch := []RawLog{hbKnock("qubesightheartbeat", lhbOwn, t0), hbKnock("qubesightheartbeat", lhbOwn, t0), hbKnock("qubesightheartbeat", lhbOwn, t0)}
	markLoginHeartbeats(batch)
	flushLoginHeartbeats(ctx, pg)
	var raw []byte
	if err := pg.QueryRow(`SELECT value FROM system_settings WHERE key = $1`, auditheartbeat.Key("10.0.0.7")).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var rec auditheartbeat.Record
	_ = json.Unmarshal(raw, &rec)
	if !rec.Login.Equal(t0) || !rec.Last.Equal(prevLast) {
		t.Fatalf("Login yazılmalı, Last değişmemeli: %+v", rec)
	}
	var seen int64
	var lastSeen time.Time
	if err := pg.QueryRow(`SELECT heartbeat_seen, last_seen_at FROM heartbeat_targets WHERE asset = '10.0.0.7'`).Scan(&seen, &lastSeen); err != nil || seen != 3 || !lastSeen.Equal(t0) {
		t.Fatalf("hedef sayaçları: %d %v %v", seen, lastSeen, err)
	}
	// The address list is read from PostgreSQL (60 s cache).
	if _, err := pg.Exec(`INSERT INTO system_settings (key, value) VALUES ($1, '["192.0.2.44"]'::jsonb)`, LoginHeartbeatClientIPsKey); err != nil {
		t.Fatal(err)
	}
	lhbIPsAt.Store(0)
	refreshLoginHeartbeatIPs(ctx, pg)
	if !lhbOwnIP("192.0.2.44") || lhbOwnIP(lhbOwn) {
		t.Fatal("adres listesi PostgreSQL'den okunmalı")
	}
}

// ---- with real databases (via environment variables; skipped if absent) ----

// Real PostgreSQL: only the heartbeat attempt in login mode writes a failed login to the server's log; that line is read with the product's PostgreSQL parser
// and (our own address = the address the server sees) recognised as a heartbeat; with another address list it is an ordinary failed login.
//
//	QUBESIGHT_TEST_HB_PG_ADDR   host:port
//	QUBESIGHT_TEST_HB_PG_ADMIN  admin DSN (to find the client address the server sees)
//	QUBESIGHT_TEST_HB_PG_LOG    the server's log file (log_line_prefix '%t:%r:%u@%d:[%p]:')
func TestLoginHeartbeatRealPostgres(t *testing.T) {
	addr, admin, logPath := os.Getenv("QUBESIGHT_TEST_HB_PG_ADDR"), os.Getenv("QUBESIGHT_TEST_HB_PG_ADMIN"), os.Getenv("QUBESIGHT_TEST_HB_PG_LOG")
	if addr == "" || admin == "" || logPath == "" {
		t.Skip("QUBESIGHT_TEST_HB_PG_* tanımlı değil")
	}
	host, port := splitHostPortT(t, addr)
	seen := seenClientIP(t, "postgres", admin, `SELECT host(inet_client_addr())`)
	start := time.Now().UTC().Add(-2 * time.Second)
	pw := "Hb" + fmt.Sprint(time.Now().UnixNano())
	_, err := dbscan.Open(context.Background(), dbscan.Params{Engine: "postgresql", Host: host, Port: port, Service: "postgres", TLS: "disable",
		Username: "qubesightheartbeat", Password: pw, Timeout: 5 * time.Second, LoginOnly: true})
	if dbscan.KindOf(err) != dbscan.KindAuth || strings.Contains(err.Error(), pw) {
		t.Fatalf("beklenen kimlik hatası: %v", err)
	}
	var line string
	deadline := time.Now().Add(5 * time.Second)
	for line == "" && time.Now().Before(deadline) {
		line = lastLogLine(t, logPath, `qubesightheartbeat`, "password authentication failed", start)
		if line == "" {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if line == "" {
		t.Fatal("sunucu günlüğünde başarısız giriş satırı yok")
	}
	if strings.Contains(line, pw) {
		t.Fatal("parola sunucu günlüğünde")
	}
	raw, kind := parseSelfManagedPostgresLine(line)
	if kind != pgServerEvent || raw.RequestType != "SESSION_CONNECT" || normalizeSucceeded(raw.Succeeded) != "FALSE" || raw.DbUser != "qubesightheartbeat" || raw.ClientIp != seen {
		t.Fatalf("ayrıştırma (%d): %+v satır=%q görülen=%s", kind, raw, line, seen)
	}
	t.Logf("gerçek satır: %s", line)
	lhbReset(t, seen)
	if !isLoginHeartbeat(&raw) {
		t.Fatalf("kendi adresimizden gelen gerçek kayıt tanınmalı: %+v", raw)
	}
	SetLoginHeartbeatClientIPs([]string{"192.0.2.250"})
	if isLoginHeartbeat(&raw) {
		t.Fatal("başka adres listesiyle olağan başarısız giriş olmalı")
	}
}

// Real MySQL (8.4, no audit plugin): only the attempt in login mode is really rejected and the server writes "Access denied"; recognition is tested through a Percona audit_log record built
// with the address and time the server saw for the same attempt (a server with the plugin writes it; the real thing in the laboratory).
//
//	QUBESIGHT_TEST_HB_MYSQL_ADDR   host:port
//	QUBESIGHT_TEST_HB_MYSQL_ADMIN  admin DSN (go-sql-driver format)
//	QUBESIGHT_TEST_HB_MYSQL_CONTAINER  container name to read the server's error log (docker logs)
func TestLoginHeartbeatRealMySQL(t *testing.T) {
	addr, admin, cont := os.Getenv("QUBESIGHT_TEST_HB_MYSQL_ADDR"), os.Getenv("QUBESIGHT_TEST_HB_MYSQL_ADMIN"), os.Getenv("QUBESIGHT_TEST_HB_MYSQL_CONTAINER")
	if addr == "" || admin == "" || cont == "" {
		t.Skip("QUBESIGHT_TEST_HB_MYSQL_* tanımlı değil")
	}
	host, port := splitHostPortT(t, addr)
	adb, err := sql.Open("mysql", admin)
	if err != nil {
		t.Fatal(err)
	}
	defer adb.Close()
	if _, err := adb.Exec(`SET GLOBAL log_error_verbosity = 3`); err != nil {
		t.Fatal(err)
	}
	seen := seenClientIP(t, "mysql", admin, `SELECT SUBSTRING_INDEX(host, ':', 1) FROM information_schema.processlist WHERE id = CONNECTION_ID()`)
	pw := "Hb" + fmt.Sprint(time.Now().UnixNano())
	at := time.Now().UTC()
	_, err = dbscan.Open(context.Background(), dbscan.Params{Engine: "mysql", Host: host, Port: port, TLS: "disable",
		Username: "qubesightheartbeat", Password: pw, Timeout: 5 * time.Second, LoginOnly: true})
	if dbscan.KindOf(err) != dbscan.KindAuth || strings.Contains(err.Error(), pw) {
		t.Fatalf("beklenen kimlik hatası: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	out, _ := exec.Command("docker", "logs", "--since", at.Add(-2*time.Second).Format(time.RFC3339), cont).CombinedOutput()
	want := fmt.Sprintf("Access denied for user 'qubesightheartbeat'@'%s'", seen)
	if !strings.Contains(string(out), want) {
		t.Fatalf("sunucu hata günlüğünde %q yok:\n%s", want, out)
	}
	rec := fmt.Sprintf(`{"audit_record":{"name":"Connect","record":"7_%s","timestamp":"%s","connection_id":"99","status":1045,"user":"qubesightheartbeat","priv_user":"","os_login":"","proxy_user":"","host":"","ip":"%s","db":""}}`,
		at.Format("2006-01-02T15:04:05"), at.Format(time.RFC3339), seen)
	raw, kind := parseMySQLSelfManagedLine(rec, nil)
	if kind != pgServerEvent || raw.RequestType != "SESSION_CONNECT" || raw.Succeeded != "FALSE" {
		t.Fatalf("ayrıştırma: %d %+v", kind, raw)
	}
	lhbReset(t, seen)
	if !isLoginHeartbeat(&raw) {
		t.Fatalf("tanınmalı: %+v", raw)
	}
	SetLoginHeartbeatClientIPs([]string{"192.0.2.250"})
	if isLoginHeartbeat(&raw) {
		t.Fatal("başka adres listesiyle olağan başarısız giriş olmalı")
	}
}

func splitHostPortT(t *testing.T, addr string) (string, int) {
	t.Helper()
	i := strings.LastIndex(addr, ":")
	var p int
	if _, err := fmt.Sscan(addr[i+1:], &p); err != nil || i < 0 {
		t.Fatalf("adres: %s", addr)
	}
	return addr[:i], p
}

func seenClientIP(t *testing.T, driver, dsn, q string) string {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ip string
	if err := db.QueryRow(q).Scan(&ip); err != nil || ip == "" {
		t.Fatalf("sunucunun gördüğü istemci adresi: %q %v", ip, err)
	}
	return ip
}

// lastLogLine: the last line after since that contains the two given parts.
func lastLogLine(t *testing.T, path, a, b string, since time.Time) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var last string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		l := sc.Text()
		if !strings.Contains(l, a) || !strings.Contains(l, b) || len(l) < 19 {
			continue
		}
		ts, err := time.Parse("2006-01-02 15:04:05", l[:19])
		if err != nil || ts.Before(since.Truncate(time.Second)) {
			continue
		}
		last = l
	}
	return last
}

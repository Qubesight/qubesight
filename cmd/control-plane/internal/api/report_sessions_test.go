// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/qubesight/control-plane/internal/db"
)

// 2.0.140 item 2: the session report, a single row per session. Edge cases with real ClickHouse.

type sessResp struct {
	Total   int                      `json:"total_count"`
	Exact   bool                     `json:"total_count_exact"`
	HasMore bool                     `json:"has_more"`
	Columns []string                 `json:"columns"`
	Data    []map[string]interface{} `json:"data"`
}

func sessRun(t *testing.T, gm *GuardiumManager, where string, args []interface{}, simple bool, from, to time.Time, size, index int, count bool, sortCol, sortOrder string) sessResp {
	t.Helper()
	rec := httptest.NewRecorder()
	req := GuardiumReportExecuteRequest{ReportName: "Tüm Oturumlar (Kaynak ve Süre)", CountOnly: count, SortColumn: sortCol, SortOrder: sortOrder}
	gm.respondSessionsReport(rec, context.Background(), req, where, args, simple,
		from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05"), size, index, time.Now())
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out sessResp
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func sessFixture(t *testing.T) (*GuardiumManager, time.Time, time.Time) {
	gm, conn := testGM(t)
	if !db.EnsureSessionMetricTables(context.Background(), conn) {
		t.Fatal("oturum olayı tabloları kurulamadı")
	}
	t0 := time.Now().UTC().Truncate(time.Second).Add(-8 * time.Hour)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	srvA := func(r stlRow) stlRow {
		r.server, r.host = "192.0.2.1", "srvA"
		r.client = "198.51.100.9"
		r.prog = "app"
		r.dbName = "crm"
		return r
	}
	conn_ := func(d time.Duration, sid, user string) stlRow {
		return srvA(stlRow{ts: at(d), reqType: "SESSION_CONNECT", session: sid, user: user})
	}
	disc := func(d time.Duration, sid, user string) stlRow {
		return srvA(stlRow{ts: at(d), reqType: "SESSION_DISCONNECT", session: sid, user: user})
	}
	rows := []stlRow{
		conn_(10*time.Minute, "1", "u1"), disc(20*time.Minute, "1", "u1"), // 1: entirely within the period
		conn_(-2*time.Hour, "2", "u2"), disc(30*time.Minute, "2", "u2"), // 2: open before the period, close inside
		conn_(2*time.Hour+50*time.Minute, "3", "u3"), disc(3*time.Hour+10*time.Minute, "3", "u3"), // 3: open inside, close after
		conn_(time.Hour, "4", "u4"), // 4: still open
		srvA(stlRow{ts: at(40 * time.Minute), reqType: "SESSION_CONNECT", session: "5", user: "u5", succ: "FALSE"}), // 5: failed login
		conn_(-3*time.Hour, "6", "u6"), disc(4*time.Hour, "6", "u6"), // 6: spans the whole period, no event inside: not listed
		conn_(5*time.Minute, "7", "u7"), disc(6*time.Minute, "7", "u7"), // 7a, 7b: the same id was reused
		conn_(50*time.Minute, "7", "u7b"), disc(55*time.Minute, "7", "u7b"),
		conn_(11*time.Minute, "", "noid"), disc(12*time.Minute, "", "noid"), // no session id: does not match, two separate rows
		conn_(-4*time.Hour, "8", "u8"), disc(-3*time.Hour-50*time.Minute, "8", "u8"), // outside the period
		// srvB: a source that never writes a close
		{ts: at(15 * time.Minute), reqType: "SESSION_CONNECT", server: "192.0.2.2", host: "srvB", session: "9", user: "ub", client: "198.51.100.8"},
		// srvC: no session event, only SQL (like the live Guardium stream): the first SQL counts as the open
		{ts: at(20 * time.Minute), server: "192.0.2.3", host: "srvC", session: "10", user: "uc", client: "198.51.100.7", verb: "SELECT", sql: "SELECT 1"},
		{ts: at(25 * time.Minute), server: "192.0.2.3", host: "srvC", session: "10", user: "uc", client: "198.51.100.7", verb: "SELECT", sql: "SELECT 2"},
	}
	stlInsert(t, conn, rows)
	return gm, t0, at(3 * time.Hour)
}

const sessWindow = "sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)"

func sessByUser(data []map[string]interface{}) map[string][]map[string]interface{} {
	out := map[string][]map[string]interface{}{}
	for _, r := range data {
		u, _ := r["DB User Name"].(string)
		out[u] = append(out[u], r)
	}
	return out
}

func TestSessionsReportOneRowPerSessionBoundaries(t *testing.T) {
	gm, from, to := sessFixture(t)
	args := []interface{}{from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05")}
	for _, simple := range []bool{true, false} {
		res := sessRun(t, gm, sessWindow, args, simple, from, to, 100, 1, false, "", "")
		by := sessByUser(res.Data)
		// 11 rows: 1, 2, 3, 4, 5, 7a, 7b, open without id, close without id, srvB, srvC (6 and 8 are not listed)
		if len(res.Data) != 11 || res.Total != 11 || !res.Exact {
			t.Fatalf("simple=%v: %d satır (toplam %d), 11 beklenir: %v", simple, len(res.Data), res.Total, by)
		}
		for _, u := range []string{"u6", "u8"} {
			if len(by[u]) != 0 {
				t.Errorf("simple=%v: %s dönem içinde olay taşımıyor, listelenmemeli", simple, u)
			}
		}
		get := func(u string) map[string]interface{} {
			if len(by[u]) != 1 {
				t.Fatalf("simple=%v: %s için %d satır, 1 beklenir", simple, u, len(by[u]))
			}
			return by[u][0]
		}
		// There is no separate DISCONNECT row: session 1 carries open, close and duration in a single row.
		r1 := get("u1")
		if r1["State"] != "closed" || r1["Session End"] == "" || r1["Session Start"] == "" || r1["Duration"] != "0:10:00" {
			t.Errorf("simple=%v: oturum 1: %v", simple, r1)
		}
		// Open before the period, close inside: once, both times filled, duration 2 h 30 min.
		r2 := get("u2")
		if r2["State"] != "closed" || r2["Session Start"] == "" || r2["Session End"] == "" || r2["Duration"] != "2:30:00" {
			t.Errorf("simple=%v: açılışı dönem öncesi oturum: %v", simple, r2)
		}
		// Open inside, close after the period: once, close filled.
		r3 := get("u3")
		if r3["State"] != "closed" || r3["Session End"] == "" || r3["Duration"] != "0:20:00" {
			t.Errorf("simple=%v: kapanışı dönem sonrası oturum: %v", simple, r3)
		}
		// Still open: state open, close empty, running duration more than 7 hours.
		r4 := get("u4")
		if r4["State"] != "open" || r4["Session End"] != "" || !strings.HasPrefix(r4["Duration"].(string), "7:") {
			t.Errorf("simple=%v: açık oturum: %v", simple, r4)
		}
		// A failed login is a separate row, without a close.
		r5 := get("u5")
		if r5["State"] != "failed" || r5["Login Succeeded"] != "FALSE" || r5["Session End"] != "" {
			t.Errorf("simple=%v: başarısız giriş: %v", simple, r5)
		}
		// Two lives of the same id: two separate correct matches.
		if len(by["u7"]) != 1 || len(by["u7b"]) != 1 || by["u7"][0]["Duration"] != "0:01:00" || by["u7b"][0]["Duration"] != "0:05:00" {
			t.Errorf("simple=%v: kimlik yeniden kullanımı: %v %v", simple, by["u7"], by["u7b"])
		}
		// Events with no session id cannot match: two separate rows (an open without a close, a close without an open).
		if len(by["noid"]) != 2 {
			t.Fatalf("simple=%v: kimliksiz olaylar: %v", simple, by["noid"])
		}
		states := by["noid"][0]["State"].(string) + "," + by["noid"][1]["State"].(string)
		if states != "close_not_recorded,open_not_recorded" && states != "open_not_recorded,close_not_recorded" {
			t.Errorf("simple=%v: kimliksiz durumlar %s", simple, states)
		}
		// A source that writes no close: not open, "close not recorded".
		if rb := get("ub"); rb["State"] != "close_not_recorded" || rb["Duration"] != "" {
			t.Errorf("simple=%v: kapanış yazmayan kaynak: %v", simple, rb)
		}
		// A source that writes no session event: the first SQL counts as the open.
		if rc := get("uc"); rc["State"] != "close_not_recorded" || rc["Session Start"] == "" {
			t.Errorf("simple=%v: yalnız SQL'li oturum: %v", simple, rc)
		}

		// Count = page = definition: count_only gives the same number.
		cnt := sessRun(t, gm, sessWindow, args, simple, from, to, 1, 1, true, "", "")
		if cnt.Total != 11 {
			t.Errorf("simple=%v: sayım %d, 11 beklenir", simple, cnt.Total)
		}
		// Paging: pages of 4 give the same 11 rows without repeats and without omissions.
		seen := map[string]bool{}
		for idx := 1; idx <= 11; idx += 4 {
			p := sessRun(t, gm, sessWindow, args, simple, from, to, 4, idx, false, "", "")
			for _, r := range p.Data {
				k := r["DB User Name"].(string) + "|" + r["Session Start"].(string) + "|" + r["State"].(string)
				if seen[k] {
					t.Errorf("simple=%v: %s iki sayfada çıktı", simple, k)
				}
				seen[k] = true
			}
		}
		if len(seen) != 11 {
			t.Errorf("simple=%v: sayfalar %d benzersiz satır verdi, 11 beklenir", simple, len(seen))
		}
	}
}

func TestSessionsReportFilterAppliesToOpenOrCloseRecord(t *testing.T) {
	gm, from, to := sessFixture(t)
	args := []interface{}{from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05"), "u2"}
	// Filter (DB user = u2): a session opened before the period still comes once with both its times; no other session comes.
	res := sessRun(t, gm, sessWindow+" AND toString(db_user) = ?", args, false, from, to, 100, 1, false, "", "")
	if len(res.Data) != 1 || res.Data[0]["DB User Name"] != "u2" || res.Data[0]["Session Start"] == "" || res.Data[0]["Session End"] == "" {
		t.Fatalf("süzgeçli oturum: %v", res.Data)
	}
}

func TestSessionsSortHeaders(t *testing.T) {
	q := sessionsOuterSQL("SELECT 1", "Duration", "asc", 10, 0)
	if !strings.Contains(q, "ORDER BY dur_s ASC") {
		t.Fatalf("süreye göre sıralama: %s", q)
	}
	q = sessionsOuterSQL("SELECT 1", "bilinmeyen", "", 10, 0)
	if !strings.Contains(q, "ORDER BY (k_time =") || !strings.Contains(q, "k_time DESC") {
		t.Fatalf("varsayılan sıralama: %s", q)
	}
}

// v2 (pair inside the window first, look the counterpart up only for unmatched keys) must return exactly the rows of v1 (whole look-around paired).
func TestSessionsV2EqualsV1(t *testing.T) {
	gm, from, to := sessFixture(t)
	// An open that lacks the user/client/program and its close that has them (v1 fills the empty fields from the close), plus a duplicate close.
	_, conn := gm, gm.Repo.Conn.(clickhouse.Conn)
	stlInsert(t, conn, []stlRow{
		{ts: from.Add(61 * time.Minute), reqType: "SESSION_CONNECT", server: "192.0.2.4", host: "srvD", session: "21"},
		{ts: from.Add(62 * time.Minute), reqType: "SESSION_DISCONNECT", server: "192.0.2.4", host: "srvD", session: "21", user: "late-user", client: "198.51.100.4", prog: "late-app", dbName: "hr"},
	})
	// Guardium login-failure exceptions and a SQL-only session on a server without session records (the classes the single-scan arm distributes):
	// 30 exception alone -> own failed row; 31 exception + SQL -> failed row, not a session; 32 exception with a failed connect record -> no extra row;
	// "" exception without an id -> failed row; 33 id "0" -> not a session; 34 SQL only -> one open-not-recorded session.
	exc := func(d time.Duration, sid, user string) stlRow {
		return stlRow{ts: from.Add(d), reqType: "EXCEPTION", server: "192.0.2.5", host: "srvE", session: sid, user: user, client: "198.51.100.5", errText: "LOGIN_FAILED: bad password"}
	}
	stlInsert(t, conn, []stlRow{
		exc(70*time.Minute, "30", "x30"),
		exc(71*time.Minute, "31", "x31"), {ts: from.Add(72 * time.Minute), server: "192.0.2.5", host: "srvE", session: "31", user: "x31", client: "198.51.100.5", verb: "SELECT", sql: "SELECT 1"},
		{ts: from.Add(73 * time.Minute), reqType: "SESSION_CONNECT", server: "192.0.2.5", host: "srvE", session: "32", user: "x32", client: "198.51.100.5", succ: "FALSE"}, exc(73*time.Minute, "32", "x32"),
		exc(74*time.Minute, "", "x00"),
		{ts: from.Add(75 * time.Minute), server: "192.0.2.5", host: "srvE", session: "0", user: "x33", client: "198.51.100.5", verb: "SELECT", sql: "SELECT 3"},
		{ts: from.Add(76 * time.Minute), server: "192.0.2.5", host: "srvE", session: "34", user: "x34", client: "198.51.100.5", verb: "SELECT", sql: "SELECT 4"},
	})
	type win struct {
		name     string
		from, to time.Time
	}
	wins := []win{
		{"fixture window", from, to},
		{"shifted: open sessions and orphans at both edges", from.Add(35 * time.Minute), from.Add(80 * time.Minute)},
		{"only a close inside", from.Add(29 * time.Minute), from.Add(31 * time.Minute)},
		{"nothing inside", from.Add(-10 * time.Hour), from.Add(-9 * time.Hour)},
		{"wide", from.Add(-12 * time.Hour), to.Add(12 * time.Hour)},
	}
	rowsOf := func(inner string, qargs []interface{}) []string {
		q := sessionsOuterSQL(inner, "", "", 1000, 0)
		rs, err := gm.Repo.Conn.Query(context.Background(), coldSQL(context.Background(), q), qargs...)
		if err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
		defer rs.Close()
		var out []string
		for rs.Next() {
			v := make([]string, len(sessionsHeaders))
			p := make([]interface{}, len(v))
			for i := range p {
				p[i] = &v[i]
			}
			if err := rs.Scan(p...); err != nil {
				t.Fatal(err)
			}
			if v[4] == "open" { // running duration moves with the clock
				if i := strings.Index(v[3], ":"); i > 0 {
					v[3] = v[3][:i]
				}
			}
			out = append(out, strings.Join(v, "|"))
		}
		sortStrings(out)
		return out
	}
	for _, w := range wins {
		for _, mode := range []string{"simple", "filtered"} {
			where, args := sessWindow, []interface{}{w.from.Format("2006-01-02 15:04:05"), w.to.Format("2006-01-02 15:04:05")}
			if mode == "filtered" {
				where += " AND toString(source) = ?"
				args = append(args, "test")
			}
			i1, a1 := sessionsInnerSQLv1(where, args, w.from, w.to, mode == "simple", false)
			i2, a2 := sessionsInnerSQL(where, args, w.from, w.to, mode == "simple", false)
			r1, r2 := rowsOf(i1, a1), rowsOf(i2, a2)
			if strings.Join(r1, "\n") != strings.Join(r2, "\n") {
				t.Errorf("%s/%s: v1 %d rows, v2 %d rows\nv1: %v\nv2: %v", w.name, mode, len(r1), len(r2), r1, r2)
			}
			if w.name == "fixture window" && mode == "simple" && len(r2) != 12+5 {
				t.Errorf("fixture window/%s: %d rows, want 17", mode, len(r2))
			}
		}
	}
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// F3 (2.0.140 lab round 2): the session SQL must read the event table ONCE per statement part (the soft cold source repeats the archive arm for every
// reference: four references meant four archive arms and 1 year page of 26-31 s). Simple path: one reference; filtered path: one for the membership set plus
// one scan. This test fails on the first round code (3 and 4 references).
func TestSessionsSQLReadsActivityTableOnce(t *testing.T) {
	to := time.Now().UTC()
	from := to.Add(-365 * 24 * time.Hour)
	for _, c := range []struct {
		simple bool
		want   int
	}{{true, 1}, {false, 2}} {
		inner, _ := sessionsInnerSQL(sessWindow, []interface{}{"a", "b"}, from, to, c.simple, false)
		if n := len(coldFromRe.FindAllString(inner, -1)) + strings.Count(inner, coldCandidateTable); n != c.want {
			t.Errorf("simple=%v: %d references to the activity table, want %d", c.simple, n, c.want)
		}
		// With the cold source in place the archive arm is built once per reference.
		ctx := context.WithValue(context.Background(), coldQueryKey{}, &coldQueryState{sub: "SELECT 1 /*arm*/"})
		out := coldSQL(ctx, inner)
		if n := strings.Count(out, "/*arm*/"); n != c.want {
			t.Errorf("simple=%v: archive arm repeated %d times, want %d", c.simple, n, c.want)
		}
		if c.simple && strings.Contains(out, "FINAL") {
			t.Errorf("simple path must read the activity table without FINAL")
		}
	}
}

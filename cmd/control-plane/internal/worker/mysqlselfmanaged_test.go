// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
)

// Fixtures are REAL audit output from MariaDB 12.3.3, Percona Server 8.0.46 and 8.4.11 (docs/testing/2.0.114/mysql-self-managed.md): the same
// deterministic workload ran on each engine (known counts below). Host names/IPs scrubbed to db1.example.com / 192.0.2.10.

func mysqlFixture(t *testing.T, name string) []string {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "mysql", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

// filterRecords: splits the audit_log_filter file into records as Filebeat multiline (pattern '^  \{$', negate, after) does.
func filterRecords(lines []string) []string {
	var recs []string
	for _, l := range lines {
		if l == "  {" || len(recs) == 0 {
			recs = append(recs, l)
			continue
		}
		recs[len(recs)-1] += "\n" + l
	}
	return recs
}

type mysqlTally struct {
	events, skips, unknown int
	byType                 map[string]int
	byVerb                 map[string]int
	failedLogins           int
	failedStmts            int
	truncated              int
	assumed                int
	raws                   []RawLog
}

func tallyMySQL(t *testing.T, n int, parse func(i int) (RawLog, pgServerKind)) *mysqlTally {
	tl := &mysqlTally{byType: map[string]int{}, byVerb: map[string]int{}}
	for i := 0; i < n; i++ {
		raw, kind := parse(i)
		switch kind {
		case pgServerSkip:
			tl.skips++
		case pgServerUnknown:
			tl.unknown++
		default:
			tl.events++
			tl.raws = append(tl.raws, raw)
			tl.byType[raw.RequestType]++
			tl.byVerb[raw.Verb]++
			if raw.RequestType == "SESSION_CONNECT" && raw.Succeeded == "FALSE" && raw.QueryCategory == "AUTH" {
				tl.failedLogins++
			}
			if raw.RequestType == "DB_SQL" && raw.Succeeded == "FALSE" && raw.Error != "" {
				tl.failedStmts++
			}
			if strings.Contains(raw.AdditionalInfo, "qs_statement_truncated") {
				tl.truncated++
			}
			if strings.Contains(raw.AdditionalInfo, "qs_time_assumed_utc") {
				tl.assumed++
			}
			if !raw.IsParsed || raw.awsRDSNative || (raw.ServerType != "MYSQL" && raw.ServerType != "CLICKHOUSE") || strings.Contains(raw.Vendor, "Amazon") || strings.Contains(raw.Product, "RDS") {
				t.Fatalf("event %d identity: %+v", i, raw)
			}
		}
	}
	return tl
}

func find(tl *mysqlTally, pred func(RawLog) bool) *RawLog {
	for i := range tl.raws {
		if pred(tl.raws[i]) {
			return &tl.raws[i]
		}
	}
	return nil
}

var istanbul = time.FixedZone("+03:00", 3*3600)

func TestMariaDBSelfManagedFile(t *testing.T) {
	lines := mysqlFixture(t, "mariadb-file.txt")
	tl := tallyMySQL(t, len(lines), func(i int) (RawLog, pgServerKind) { return parseMySQLSelfManagedLine(lines[i], istanbul) })
	// Workload: 3 OK sessions (root, qs_app, root), 3 failed logins, 25 statements, 15 non-internal table accesses; 34 implicit mysql.* table rows are noise.
	if tl.events != 52 || tl.skips != 34 || tl.unknown != 0 {
		t.Fatalf("events %d skips %d unknown %d", tl.events, tl.skips, tl.unknown)
	}
	if tl.byType["SESSION_CONNECT"] != 6 || tl.byVerb["CONNECT"] != 3 || tl.failedLogins != 3 || tl.byType["SESSION_DISCONNECT"] != 6 || tl.byType["DB_SQL"] != 25 || tl.byType["DB_ACCESS"] != 15 {
		t.Fatalf("types %v verbs %v failed %d", tl.byType, tl.byVerb, tl.failedLogins)
	}
	if tl.failedStmts != 2 || tl.truncated != 0 || tl.assumed != 0 {
		t.Fatalf("failed stmts %d truncated %d assumed %d", tl.failedStmts, tl.truncated, tl.assumed)
	}
	fl := find(tl, func(r RawLog) bool { return r.Verb == "FAILED_CONNECT" && r.DbUser == "nobody" })
	if fl == nil || fl.RequestType != "SESSION_CONNECT" || fl.QueryCategory != "AUTH" || fl.Succeeded != "FALSE" || !strings.HasPrefix(fl.Error, "1045") ||
		fl.ClientIp != "192.0.2.10" || fl.ClientPort != "58616" || fl.SessionId != "9" || fl.ServerHostname != "db1.example.com" || fl.Vendor != "MariaDB" || fl.SqlTimestamp != "2026-11-26 18:13:18.000" {
		t.Fatalf("failed login: %+v", fl)
	}
	ok := find(tl, func(r RawLog) bool { return r.Verb == "CONNECT" && r.DbUser == "qs_app" })
	if ok == nil || ok.Succeeded != "TRUE" || ok.DbName != "wl" || ok.RequestType != "SESSION_CONNECT" {
		t.Fatalf("login: %+v", ok)
	}
	ro := find(tl, func(r RawLog) bool { return r.Verb == "CONNECT" && r.DbUser == "root" })
	if ro == nil || ro.ClientHostname != "localhost" || ro.ClientIp != "" {
		t.Fatalf("local login: %+v", ro)
	}
	nope := find(tl, func(r RawLog) bool { return r.SqlQuery == "SELECT * FROM nope" })
	if nope == nil || nope.Succeeded != "FALSE" || !strings.HasPrefix(nope.Error, "1146") || nope.Verb != "SELECT" || nope.DbName != "wl" {
		t.Fatalf("error stmt: %+v", nope)
	}
	den := find(tl, func(r RawLog) bool { return r.SqlQuery == "SELECT * FROM mysql.user" })
	if den == nil || den.Succeeded != "FALSE" || !strings.HasPrefix(den.Error, "1142") {
		t.Fatalf("denied stmt: %+v", den)
	}
	ml := find(tl, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "multi\nline") })
	if ml == nil || ml.SqlQuery != "INSERT INTO events(note)\n VALUES\n ('multi\nline')" || ml.Verb != "INSERT" {
		t.Fatalf("multi-line: %+v", ml)
	}
	tr := find(tl, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "Şişli") })
	if tr == nil || tr.SqlQuery != `INSERT INTO events(note) VALUES ('Şişli Çağlayan "çift" ''tek'' \ ters')` {
		t.Fatalf("turkish: %+v", tr)
	}
	big := find(tl, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "INSERT INTO events(note) VALUES ('xxxx") })
	if big == nil || len(big.SqlQuery) < 9000 || big.AdditionalInfo != "" {
		t.Fatalf("big: %v", big)
	}
	if find(tl, func(r RawLog) bool { return r.SqlQuery == "ROLLBACK" }) == nil || find(tl, func(r RawLog) bool { return r.SqlQuery == "BEGIN" }) == nil {
		t.Fatal("transaction statements missing")
	}
	dd := find(tl, func(r RawLog) bool { return r.RequestType == "DB_ACCESS" && r.Verb == "DROP" })
	if dd == nil || dd.Objects != "events" || dd.DbName != "wl" || dd.QueryCategory != "DDL" || len(dd.AffectedTables) != 1 {
		t.Fatalf("table access: %+v", dd)
	}
	cu := find(tl, func(r RawLog) bool { return strings.HasPrefix(r.SqlQuery, "CREATE USER 'qs_app'") })
	if cu == nil || cu.SqlQuery != "CREATE USER 'qs_app'@'%' IDENTIFIED BY *****" || cu.Verb != "CREATE" {
		t.Fatalf("create user: %+v", cu)
	}

	// Same lines without any zone information: time assumed UTC, every event flagged.
	tl2 := tallyMySQL(t, len(lines), func(i int) (RawLog, pgServerKind) { return parseMySQLSelfManagedLine(lines[i], nil) })
	if tl2.assumed != 52 {
		t.Fatalf("assumed-UTC events %d", tl2.assumed)
	}
	if r := find(tl2, func(r RawLog) bool { return r.Verb == "FAILED_CONNECT" && r.DbUser == "nobody" }); r.SqlTimestamp != "2026-11-26 21:13:18.000" {
		t.Fatalf("assumed UTC time %s", r.SqlTimestamp)
	}
}

func TestMariaDBSelfManagedSyslog(t *testing.T) {
	mysqlNow = func() time.Time { return time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC) }
	defer func() { mysqlNow = time.Now }()
	for _, name := range []string{"mariadb-syslog-5424.txt", "mariadb-syslog-3164.txt"} {
		lines := mysqlFixture(t, name)
		tl := tallyMySQL(t, len(lines), func(i int) (RawLog, pgServerKind) { return parseMySQLSyslog(lines[i], "198.51.100.7") })
		// rsyslog cut the 9 KB statement at 8 KiB: usable (user precedes the statement) -> stored and tagged.
		if tl.events != 52 || tl.skips != 34 || tl.unknown != 0 || tl.truncated != 1 {
			t.Fatalf("%s: events %d skips %d unknown %d truncated %d", name, tl.events, tl.skips, tl.unknown, tl.truncated)
		}
		if tl.byType["SESSION_CONNECT"] != 6 || tl.failedLogins != 3 || tl.byType["SESSION_DISCONNECT"] != 6 || tl.byType["DB_SQL"] != 25 || tl.byType["DB_ACCESS"] != 15 || tl.failedStmts != 2 {
			t.Fatalf("%s: types %v failed %d", name, tl.byType, tl.failedLogins)
		}
		fl := find(tl, func(r RawLog) bool { return r.Verb == "FAILED_CONNECT" && r.DbUser == "nobody" })
		if fl == nil || fl.ServerHostname != "db1.example.com" || fl.LogSource != "syslog:198.51.100.7" || !strings.HasPrefix(fl.Error, "1045") || fl.ClientIp != "192.0.2.10" {
			t.Fatalf("%s failed login: %+v", name, fl)
		}
		if name == "mariadb-syslog-5424.txt" {
			// header "2026-11-26T21:18:10....+03:00" -> 18:18:10 UTC, no assumption
			if tl.assumed != 0 || !strings.HasPrefix(fl.SqlTimestamp, "2026-11-26 18:18:1") {
				t.Fatalf("5424 time %s assumed %d", fl.SqlTimestamp, tl.assumed)
			}
		} else if tl.assumed != 52 || !strings.HasPrefix(fl.SqlTimestamp, "2026-11-26 21:18:1") {
			// RFC 3164 has neither zone nor year: wall time taken as UTC and flagged.
			t.Fatalf("3164 time %s assumed %d", fl.SqlTimestamp, tl.assumed)
		}
		tr := find(tl, func(r RawLog) bool { return strings.Contains(r.AdditionalInfo, "qs_statement_truncated") })
		if tr == nil || !strings.HasPrefix(tr.SqlQuery, "INSERT INTO events(note) VALUES ('xxxx") || tr.DbUser != "qs_app" || tr.Succeeded != "" {
			t.Fatalf("%s truncated: %+v", name, tr)
		}
		ml := find(tl, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "multi\nline") })
		if ml == nil || ml.SqlQuery != "INSERT INTO events(note)\n VALUES\n ('multi\nline')" {
			t.Fatalf("%s multi-line: %+v", name, ml)
		}
	}
}

func TestPerconaAuditLogJSON(t *testing.T) {
	lines := mysqlFixture(t, "percona80-json-file.txt")
	tl := tallyMySQL(t, len(lines), func(i int) (RawLog, pgServerKind) { return parseMySQLSelfManagedLine(lines[i], istanbul) })
	// Workload: 3 sessions + 3 failed logins, 29 statements (2 failed), 3 disconnects. Time is UTC ("Z"): the supplied zone must not matter.
	if tl.events != 38 || tl.skips != 0 || tl.unknown != 0 || tl.byType["SESSION_CONNECT"] != 6 || tl.failedLogins != 3 || tl.byType["SESSION_DISCONNECT"] != 3 || tl.byType["DB_SQL"] != 29 || tl.failedStmts != 2 || tl.assumed != 0 {
		t.Fatalf("events %d skips %d unknown %d types %v failed %d/%d", tl.events, tl.skips, tl.unknown, tl.byType, tl.failedLogins, tl.failedStmts)
	}
	fl := find(tl, func(r RawLog) bool { return r.Verb == "FAILED_CONNECT" && r.DbUser == "nobody" })
	if fl == nil || fl.ClientIp != "192.0.2.10" || fl.Succeeded != "FALSE" || !strings.HasPrefix(fl.Error, "1045") || fl.Vendor != "Percona" || fl.SessionId == "" {
		t.Fatalf("failed login: %+v", fl)
	}
	q := find(tl, func(r RawLog) bool { return r.SqlQuery == "INSERT INTO events(note) VALUES ('one')" })
	if q == nil || q.DbUser != "qs_app" || q.DbName != "wl" || q.ClientIp != "192.0.2.10" || q.Verb != "INSERT" || q.Succeeded != "TRUE" || q.RequestType != "DB_SQL" || !strings.HasPrefix(q.SqlTimestamp, "2026-11-26 18:25:") {
		t.Fatalf("stmt: %+v", q)
	}
	rq := find(tl, func(r RawLog) bool { return r.SqlQuery == "CREATE DATABASE wl" })
	if rq == nil || rq.DbUser != "root" || rq.ClientHostname != "localhost" || rq.ClientIp != "" {
		t.Fatalf("root stmt: %+v", rq)
	}
	if e := find(tl, func(r RawLog) bool { return r.SqlQuery == "SELECT * FROM mysql.user" }); e == nil || e.Succeeded != "FALSE" || !strings.HasPrefix(e.Error, "1142") {
		t.Fatalf("denied: %+v", e)
	}
	if e := find(tl, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "Şişli") }); e == nil || e.SqlQuery != `INSERT INTO events(note) VALUES ('Şişli Çağlayan "çift" ''tek'' \ ters')` {
		t.Fatalf("turkish: %+v", e)
	}
	if e := find(tl, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "multi\nline") }); e == nil {
		t.Fatal("multi-line missing")
	}
	if e := find(tl, func(r RawLog) bool { return len(r.SqlQuery) > 9000 }); e == nil || e.AdditionalInfo != "" {
		t.Fatal("9 KB statement missing")
	}
	// Server start/stop records are noise.
	for _, l := range []string{
		`{"audit_record":{"name":"Audit","record":"7305149_2026-11-26T18:20:47","timestamp":"2026-11-26T18:20:49Z","mysql_version":"8.0.46-37","startup_optionsi":"","os_version":"x86_64-Linux"}}`,
		`{"audit_record":{"name":"NoAudit","record":"1_2026-11-26T18:20:44","timestamp":"2026-11-26T18:20:47Z","mysql_version":"8.0.46-37","startup_optionsi":"--skip-networking","os_version":"x86_64-Linux"}}`,
		`{"audit_record":{"name":"Shutdown","record":"9_2026-11-26T18:20:44","timestamp":"2026-11-26T18:20:47Z","connection_id":"0","status":0}}`,
	} {
		if _, kind := parseMySQLSelfManagedLine(l, nil); kind != pgServerSkip {
			t.Errorf("lifecycle record kind %v: %s", kind, l)
		}
	}
	// SYSLOG handler: RFC 5424 and 3164; the 8 KiB rsyslog cut makes the JSON invalid -> stays visible (never a half event).
	for _, name := range []string{"percona80-json-syslog-5424.txt", "percona80-json-syslog-3164.txt"} {
		sl := mysqlFixture(t, name)
		tl := tallyMySQL(t, len(sl), func(i int) (RawLog, pgServerKind) { return parseMySQLSyslog(sl[i], "198.51.100.7") })
		if tl.events != 37 || tl.unknown != 1 || tl.failedLogins != 3 || tl.byType["DB_SQL"] != 28 || tl.assumed != 0 {
			t.Fatalf("%s: events %d unknown %d failed %d types %v", name, tl.events, tl.unknown, tl.failedLogins, tl.byType)
		}
		if r := tl.raws[0]; r.ServerHostname != "db1.example.com" || r.LogSource != "syslog:198.51.100.7" {
			t.Fatalf("%s: %+v", name, r)
		}
	}
}

func TestMySQLFilterComponentJSON(t *testing.T) {
	recs := filterRecords(mysqlFixture(t, "percona84-filter-json.txt"))
	if recs[0] != "[" {
		t.Fatalf("first multiline event %q", recs[0])
	}
	recs = recs[1:]
	tl := tallyMySQL(t, len(recs), func(i int) (RawLog, pgServerKind) { return parseMySQLSelfManagedLine(recs[i], istanbul) })
	// Workload: 3 OK sessions, 3 failed logins, 32 statements (5 failed: nope, mysql.user, 3 client probes "select $$"), 11 table accesses.
	if len(recs) != 52 || tl.events != 52 || tl.unknown != 0 || tl.byType["SESSION_CONNECT"] != 6 || tl.failedLogins != 3 || tl.byType["SESSION_DISCONNECT"] != 3 || tl.byType["DB_SQL"] != 32 || tl.byType["DB_ACCESS"] != 11 || tl.failedStmts != 5 {
		t.Fatalf("recs %d events %d unknown %d types %v failed %d/%d", len(recs), tl.events, tl.unknown, tl.byType, tl.failedLogins, tl.failedStmts)
	}
	fl := find(tl, func(r RawLog) bool { return r.Verb == "FAILED_CONNECT" })
	if fl == nil || fl.ClientIp != "192.0.2.10" || fl.Succeeded != "FALSE" || !strings.HasPrefix(fl.Error, "1045") || fl.DbUser == "" || fl.QueryCategory != "AUTH" {
		t.Fatalf("failed login: %+v", fl)
	}
	// "timestamp" 21:25:xx is server-local (+03:00) -> 18:25 UTC; without a zone it is assumed UTC and flagged.
	if !strings.HasPrefix(fl.SqlTimestamp, "2026-11-26 18:25:") {
		t.Fatalf("time %s", fl.SqlTimestamp)
	}
	tl2 := tallyMySQL(t, len(recs), func(i int) (RawLog, pgServerKind) { return parseMySQLSelfManagedLine(recs[i], nil) })
	if tl2.assumed != 52 {
		t.Fatalf("assumed %d", tl2.assumed)
	}
	q := find(tl, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "multi\nline") && r.RequestType == "DB_SQL" })
	if q == nil || q.Verb != "INSERT" || q.DbUser != "qs_app" {
		t.Fatalf("multi-line: %+v", q)
	}
	if e := find(tl, func(r RawLog) bool { return r.SqlQuery == "SELECT * FROM nope" }); e == nil || e.Succeeded != "FALSE" || !strings.HasPrefix(e.Error, "1146") {
		t.Fatalf("error: %+v", e)
	}
	ta := find(tl, func(r RawLog) bool { return r.RequestType == "DB_ACCESS" && r.Verb == "UPDATE" })
	if ta == nil || ta.Objects != "wl.events" || ta.QueryCategory != "DML_MODIFY" || ta.DbName != "wl" {
		t.Fatalf("table access: %+v", ta)
	}
	// format_unix_timestamp=ON: "time" (UTC microseconds) wins over the zoneless "timestamp" and needs no zone.
	ur := filterRecords(mysqlFixture(t, "percona84-filter-json-unixtime.txt"))[1:]
	tl3 := tallyMySQL(t, len(ur), func(i int) (RawLog, pgServerKind) { return parseMySQLSelfManagedLine(ur[i], nil) })
	if tl3.events != 10 || tl3.assumed != 0 || !strings.HasPrefix(tl3.raws[0].SqlTimestamp, "2026-11-26 18:26:45.") {
		t.Fatalf("unix time: %d events assumed %d %s", tl3.events, tl3.assumed, tl3.raws[0].SqlTimestamp)
	}
	// Last record of the file: ends with the closing bracket; separator comma form.
	last := "  {\n    \"timestamp\": \"2026-11-26 21:25:23\",\n    \"id\": 5,\n    \"class\": \"connection\",\n    \"event\": \"disconnect\",\n    \"connection_id\": 11,\n    \"account\": { \"user\": \"root\", \"host\": \"localhost\" },\n    \"login\": { \"user\": \"root\", \"os\": \"\", \"ip\": \"\", \"proxy\": \"\" },\n    \"connection_data\": {\n      \"connection_type\": \"socket\"\n    }\n  }\n]"
	if r, kind := parseMySQLSelfManagedLine(last, istanbul); kind != pgServerEvent || r.Verb != "DISCONNECT" || r.RequestType != "SESSION_DISCONNECT" {
		t.Fatalf("last record: %v %+v", kind, r)
	}
	// startup record (real shape) is noise
	startup := "  {\n    \"timestamp\": \"2026-11-26 21:24:45\",\n    \"id\": 0,\n    \"class\": \"audit\",\n    \"event\": \"startup\",\n    \"connection_id\": 0,\n    \"account\": { \"user\": \"\", \"host\": \"\" },\n    \"login\": { \"user\": \"\", \"os\": \"\", \"ip\": \"\", \"proxy\": \"\" },\n    \"startup_data\": {\n      \"server_id\": 1,\n      \"os_version\": \"x86_64-Linux\",\n      \"mysql_version\": \"8.4.11-12\",\n      \"args\": [\n        \"/usr/sbin/mysqld\"\n      ]\n    }\n  },"
	if _, kind := parseMySQLSelfManagedLine(startup, nil); kind != pgServerSkip {
		t.Fatalf("startup kind %v", kind)
	}
	for _, l := range []string{"[", "]", ","} {
		if _, kind := parseMySQLSelfManagedLine(l, nil); kind != pgServerSkip {
			t.Fatalf("bracket %q kind %v", l, kind)
		}
	}
}

func TestMySQLSelfManagedStrict(t *testing.T) {
	for _, l := range []string{
		"",
		`{ "atype" : "authCheck", "ts" : { "$date" : "2026-09-09T22:37:40.623+03:00" }, "result" : 0 }`,
		`{"description":"x","real_userid":{"user":"a"},"timestamp":"2026-09-09T22:38:47.634+03:00"}`,
		`LEEF:1.0|IBM|Guardium|11|x|dbUser=a`,
		`{"class":"connection","event":"connect"}`, // no time, no data
		`{"class":"x","event":"y","timestamp":"2026-01-01 00:00:00","connection_data":{}}`,
		`{"audit_record":{"name":"Query"}}`,
		`{"audit_record":{"name":"Binlog Dump","timestamp":"2026-11-26T18:25:17Z"}}`,
		`{"audit_record":{"name":"Query","timestamp":"2026-11-26T18:25:17Z","sqltext":""}}`,
		`{"audit_record":{"name":"Query","timestamp":"2026-11-26T18:25:17Z","sqltext":"select 1","user":"a"`, // truncated JSON
		`{"timestamp":"2026-11-26 15:25:10","class":"general","event":"status","general_data":{"query":"select 1"`,
		`2026-11-26 15:25:10.123 UTC [4242] qs_app@wldb LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`, // PostgreSQL
		`2026-11-26 15:25:10 UTC:127.0.0.1(51234):qs_app@wldb:[4242]:LOG:  connection authorized: user=qs_app database=wldb`,
		`20261126 21:13:16,c7fb7a68da04,qs_app`,                        // too few fields
		`20261126 21:13:16,h,u,10.0.0.1,5,1,SELECT,db,'x',0`,           // unknown op
		`20261126 21:13:16,h,u,10.0.0.1,5,1,QUERY,db,'unterminated`,    // short + unterminated: not a real cut
		`20261126 21:13:16,h,a,10.0.0.9,1,1,QUERY,prod,'DROP TABLE t'`, // missing retcode is tolerated by the cloud parser only when well-formed
		`Nov 26 15:44:12 h su: session opened for user root`,
		`<134>1 2026-11-26T15:25:10Z h app - - - random text`,
		`2026-11-26T15:25:10.123Z INFO something else`,
	} {
		if r, kind := parseMySQLSelfManagedLine(l, nil); kind == pgServerEvent && l != `20261126 21:13:16,h,a,10.0.0.9,1,1,QUERY,prod,'DROP TABLE t'` {
			t.Errorf("must stay unrecognised: %q -> %+v", l, r)
		}
	}
	hdr := `<134>1 2026-11-26T15:44:12.000000+00:00 myhost mysqld 1 - - `
	for _, l := range []string{
		hdr + `{"atype":"x"}`, hdr + `hello world`, `garbage`, `<13>Nov 26 15:44:12 h su: session opened`,
		hdr + `2026-11-26 15:25:10 UTC:127.0.0.1(1):u@d:[7]:LOG:  AUDIT: SESSION,1,1,WRITE,INSERT,TABLE,public.t,"insert into t",<not logged>`,
		hdr + `LEEF:1.0|IBM|Guardium|11.3|x|dbUser=a`,
		hdr + `a,b,c,d,e,f,g`,
	} {
		if _, kind := parseMySQLSyslog(l, "p"); kind != pgServerUnknown {
			t.Errorf("syslog must not match: %q kind %v", l, kind)
		}
	}
	// Taught rule / other parsers keep priority: a PostgreSQL line is not claimed by the MySQL parser.
	if _, kind := parsePostgresSyslog(hdr+smAudit, "p"); kind != pgServerEvent {
		t.Fatal("postgres no longer parsed")
	}
}

func TestMySQLSelfManagedFilebeat(t *testing.T) {
	_ = takeDrops()
	// MariaDB file line, host.name = filebeat host, zone from event.timezone
	line := mysqlFixture(t, "mariadb-file.txt")[0]
	env := string(wrapEnvelope(line))
	env = strings.Replace(env, `"log":{`, `"event":{"timezone":"+03:00"},"log":{`, 1)
	raw, ok := tryDecodeFilebeat([]byte(env))
	if !ok || !raw.IsParsed || raw.Source != "filebeat:dbowner.corp.example" || raw.LogSource != "filebeat:dbowner.corp.example" || raw.Signature == "" || raw.Vendor != "MariaDB" || raw.SqlTimestamp != "2026-11-26 18:13:16.000" {
		t.Fatalf("maria filebeat: %+v", raw)
	}
	// without event.timezone: assumed UTC and flagged
	raw2, _ := tryDecodeFilebeat(wrapEnvelope(line))
	if !raw2.IsParsed || raw2.SqlTimestamp != "2026-11-26 21:13:16.000" || !strings.Contains(raw2.AdditionalInfo, "qs_time_assumed_utc") {
		t.Fatalf("maria filebeat no tz: %+v", raw2)
	}
	// identical statement in the same second, different query id -> different signature; same line again -> same signature
	a := `20261126 21:13:16,db1,qs_app,192.0.2.10:1,6,11,QUERY,wl,'select 1',0`
	b := `20261126 21:13:16,db1,qs_app,192.0.2.10:1,6,12,QUERY,wl,'select 1',0`
	ra, _ := tryDecodeFilebeat(wrapEnvelope(a))
	rb, _ := tryDecodeFilebeat(wrapEnvelope(b))
	ra2, _ := tryDecodeFilebeat(wrapEnvelope(a))
	if ra.Signature == rb.Signature || ra.Signature != ra2.Signature {
		t.Fatal("signature identity")
	}
	// Percona JSON line
	pl := mysqlFixture(t, "percona80-json-file.txt")[4]
	rp, _ := tryDecodeFilebeat(wrapEnvelopeJSON(pl))
	if !rp.IsParsed || rp.Vendor != "Percona" || rp.ServerHostname != "dbowner.corp.example" || rp.RequestType != "DB_SQL" {
		t.Fatalf("percona filebeat: %+v", rp)
	}
	// audit_log_filter records (multiline) incl. "[" and noise
	recs := filterRecords(mysqlFixture(t, "percona84-filter-json.txt"))
	if r, _ := tryDecodeFilebeat(wrapEnvelopeJSON(recs[0])); !r.Ignored || dropsFor(DropKindBuiltin, "mysql_server_log") != 1 {
		t.Fatalf("[ line: %+v", r)
	}
	rc, _ := tryDecodeFilebeat(wrapEnvelopeJSON(recs[1]))
	if !rc.IsParsed || rc.Vendor != "MySQL" || rc.RequestType != "SESSION_CONNECT" || rc.Signature == "" {
		t.Fatalf("component filebeat: %+v", rc)
	}
	// MongoDB / Couchbase / PostgreSQL unchanged
	if r, _ := tryDecodeFilebeat(wrapEnvelope(mongoInsertAudit)); r.ServerType != "MONGODB" || !r.IsParsed {
		t.Fatalf("mongo changed: %+v", r)
	}
	if r, _ := tryDecodeFilebeat(wrapEnvelope(couchbaseSelectAudit)); !r.IsParsed || r.Vendor == "MariaDB" || r.Vendor == "MySQL" {
		t.Fatalf("couchbase changed: %+v", r)
	}
	if r, _ := tryDecodeFilebeat(wrapEnvelope(smAudit)); r.Vendor != "PostgreSQL" {
		t.Fatalf("postgres changed: %+v", r)
	}
	if r, _ := tryDecodeFilebeat(wrapEnvelope("just a text line")); r.IsParsed || r.Ignored {
		t.Fatalf("plain text: %+v", r)
	}
	_ = takeDrops()
}

func TestAppendDecodedParsesSelfManagedMySQLSyslog(t *testing.T) {
	_ = takeDrops()
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	mk := func(payload string) kafka.Message {
		b, _ := json.Marshal(map[string]any{"host": "172.31.14.5", "is_parsed": false, "db_user": "unknown", "raw_payload": payload})
		return kafka.Message{Topic: "raw-db-logs", Value: b, Offset: 5}
	}
	for _, name := range []string{"mariadb-syslog-5424.txt", "percona80-json-syslog-5424.txt"} {
		batch := w.appendDecoded(nil, mk(mysqlFixture(t, name)[3]))
		if len(batch) != 1 || !batch[0].IsParsed || batch[0].ServerType != "MYSQL" || batch[0].ServerHostname != "db1.example.com" {
			t.Fatalf("%s: %+v", name, batch)
		}
	}
	batch := w.appendDecoded(nil, mk(`<134>1 2026-11-26T15:44:12Z h qs-tls-check - - - hello`))
	if len(batch) != 1 || batch[0].IsParsed {
		t.Fatalf("other syslog must stay quarantined: %+v", batch)
	}
	// internal mysql.* table access row -> Ignored (noise)
	var internal string
	for _, l := range mysqlFixture(t, "mariadb-syslog-5424.txt") {
		if strings.Contains(l, ",WRITE,mysql,global_priv,") {
			internal = l
			break
		}
	}
	batch = w.appendDecoded(nil, mk(internal))
	if len(batch) != 1 || !batch[0].Ignored {
		t.Fatalf("noise: %+v", batch)
	}
}

// Real Filebeat 9.5.3 output (add_locale -> event.timezone "+03:00"; multiline for audit_log_filter) of the same three workloads, fed through the
// Filebeat decoder exactly as the Kafka consumer does.
func TestMySQLSelfManagedRealFilebeatEnvelopes(t *testing.T) {
	_ = takeDrops()
	lines := mysqlFixture(t, "filebeat-envelopes.ndjson")
	type c struct{ events, ignored, other int }
	got := map[string]*c{}
	var failedByPath = map[string]int{}
	for _, l := range lines {
		var meta struct {
			Log struct{ File struct{ Path string } }
		}
		if err := json.Unmarshal([]byte(l), &meta); err != nil {
			t.Fatal(err)
		}
		k := filepath.Base(meta.Log.File.Path)
		if got[k] == nil {
			got[k] = &c{}
		}
		raw, ok := tryDecodeFilebeat([]byte(l))
		switch {
		case !ok:
			got[k].other++
		case raw.Ignored:
			got[k].ignored++
		case raw.IsParsed:
			got[k].events++
			if raw.ServerHostname == "" || raw.Source != "filebeat:db1.example.com" || raw.Signature == "" || !strings.HasPrefix(raw.SqlTimestamp, "2026-11-26 18:") {
				t.Fatalf("%s: %+v", k, raw)
			}
			if raw.RequestType == "SESSION_CONNECT" && raw.Succeeded == "FALSE" {
				failedByPath[k]++
			}
		default:
			got[k].other++
		}
	}
	m, p, f := got["server_audit.log"], got["audit.log"], got["audit_filter.20261126T212645.log"]
	if m == nil || p == nil || f == nil || *m != (c{52, 34, 0}) || *p != (c{38, 0, 0}) || *f != (c{52, 0, 0}) {
		t.Fatalf("maria %+v percona %+v component %+v", m, p, f)
	}
	if failedByPath["server_audit.log"] != 3 || failedByPath["audit.log"] != 3 || failedByPath["audit_filter.20261126T212645.log"] != 3 {
		t.Fatalf("failed logins %v", failedByPath)
	}
	if n := dropsFor(DropKindBuiltin, "mysql_server_log"); n != 34 {
		t.Fatalf("noise drops %d", n)
	}
	_ = takeDrops()
}

// Real rsyslog 8.2312 output with the predefined RSYSLOG_SyslogProtocol23Format: (a) imfile of the MariaDB file (record keeps its own server-local
// time; zone from the header offset), (b) imuxsock of server_audit_output_type=syslog with global(maxMessageSize="64k") (9 KB statement intact).
func TestMariaDBSelfManagedRealRsyslogForwarding(t *testing.T) {
	imfile := `<142>1 2026-11-26T21:37:20.832336+03:00 db1.example.com mariadb-audit - - - 20261126 21:37:20,db1.example.com,root,localhost,11,33,QUERY,,'select 1 as imfile_probe',0`
	raw, kind := parseMySQLSyslog(imfile, "198.51.100.7")
	if kind != pgServerEvent || raw.SqlTimestamp != "2026-11-26 18:37:20.000" || raw.SqlQuery != "select 1 as imfile_probe" || strings.Contains(raw.AdditionalInfo, "assumed") || raw.ServerHostname != "db1.example.com" {
		t.Fatalf("imfile: %v %+v", kind, raw)
	}
	big := strings.Repeat("x", 9000)
	ux := `<142>1 2026-11-26T21:37:18.638070+03:00 db1.example.com mysql-server_auditing - - -  db1.example.com,root,localhost,3,1,QUERY,,'select "` + big + `" as big',0`
	raw, kind = parseMySQLSyslog(ux, "198.51.100.7")
	if kind != pgServerEvent || raw.SqlTimestamp != "2026-11-26 18:37:18.000" || len(raw.SqlQuery) != len(`select "`)+9000+len(`" as big`) || raw.AdditionalInfo != "" {
		t.Fatalf("uxsock: %v %d %q", kind, len(raw.SqlQuery), raw.AdditionalInfo)
	}
}

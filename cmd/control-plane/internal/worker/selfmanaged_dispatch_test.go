// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/segmentio/kafka-go"
)

// Dispatch safety of ALL self-managed engines together (2.0.114 integration).
//
// Every engine's real (HANA: documented/synthetic) fixture is pushed through the real entry points:
//   - syslog path:   (*IngestionWorker).appendDecoded with a Vector "is_parsed=false" message
//   - Filebeat path: tryDecodeFilebeat / mapFilebeatEvent with a Filebeat (or Winlogbeat) envelope
// and the result is attributed to the engine that claimed it (parsed event by ServerType/Vendor, built-in drop by its drop id, slow-log block by
// its metric). Rules asserted:
//   1. on a path the engine supports, EVERY line of its fixture is claimed by exactly that engine;
//   2. on any other path/form it is claimed by that engine or by nobody - never by another engine;
//   3. lines that belong to nobody (other syslog, Guardium LEEF/JSON, random text) are claimed by nobody;
//   4. cross-matrix: every recogniser called directly on every other engine's fixture accepts nothing.
// Dispatch order (see docs/testing/2.0.114/integration.md): syslog = PostgreSQL, HANA, MySQL family, Oracle; Filebeat text = MySQL slow-log block,
// Winlogbeat 33205, Oracle, PostgreSQL, HANA, MySQL family (then ClickHouse rows); Filebeat JSON = MySQL family / ClickHouse, Oracle export, SQL Server
// export, MongoDB, Couchbase. Exclusivity does not depend on the order: each recogniser is strict on its own markers.

type dxItem struct {
	owner string // "pg", "hana", "mysql:MariaDB", "clickhouse", "mssql", "oracle", "mongodb", "couchbase", "slowlog", "none"
	name  string
	line  string // the record itself (file line / syslog wire line / JSON row)
	// native paths on which the engine must claim this line (rule 1)
	syslog, file bool
	env          []byte // a complete Filebeat/Winlogbeat envelope (file path only)
}

func dxFile(t *testing.T, rel string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", rel))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.TrimRight(string(b), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func dxEnvelope(t *testing.T, msg string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"@metadata": map[string]any{"beat": "filebeat"}, "agent": map[string]any{"type": "filebeat", "name": "db1"},
		"input": map[string]any{"type": "filestream"}, "host": map[string]any{"name": "db1.example.com", "ip": []string{"192.0.2.10"}},
		"event": map[string]any{"timezone": "+03:00"}, "message": msg,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func dxCorpus(t *testing.T) []dxItem {
	t.Helper()
	var c []dxItem
	add := func(owner, name string, lines []string, syslog, file bool) {
		for i, l := range lines {
			if strings.TrimSpace(l) == "" {
				continue
			}
			c = append(c, dxItem{owner: owner, name: fmt.Sprintf("%s#%d", name, i+1), line: l, syslog: syslog, file: file})
		}
	}
	// PostgreSQL (consts of pgselfmanaged_test.go): file lines; syslog-wrapped by rsyslog imfile
	add("pg", "pg-file", []string{smAudit, smAuthz, smDisc, smFail, smErr, smNoise, defAudit, debAudit, debAuthz, defAuthz, defFail, defDisc, defNoise}, false, true)
	var pgWire []string
	for _, l := range []string{smAudit, smAuthz, smFail, smErr, smNoise, defAudit} {
		pgWire = append(pgWire, "<134>1 2026-11-26T15:44:12+03:00 pghost postgres 1 - - "+l)
	}
	add("pg", "pg-syslog", pgWire, true, false)
	// SAP HANA: synthetic documented-layout lines, then REAL captures (syslog 55 fields, SYSTEMDB, CSV 54 fields, SYS.AUDIT_LOG export rows)
	for _, f := range []string{"real-syslog-sample.txt", "real-syslog-systemdb.txt"} {
		add("hana", "hana-"+f, dxFile(t, "hana/"+f), true, false)
	}
	add("hana", "hana-real-csv", dxFile(t, "hana/real-csv-sample.txt"), false, true)
	add("hana", "hana-real-export", hanaGz(t, "real-run-export.jsonl.gz")[:200], false, true)
	add("hana", "hana-real-run-syslog", hanaGz(t, "real-run-syslog.log.gz")[:200], true, false)
	add("hana", "hana-real-run-csv", hanaGz(t, "real-run-csv.csv.gz")[:200], false, true)
	for _, f := range []string{"audit_new.log", "audit_quoted.log", "audit_truncated.log"} {
		add("hana", "hana-"+f, dxFile(t, "hana/"+f), false, true)
		var wire []string
		for _, l := range dxFile(t, "hana/"+f) {
			wire = append(wire, "<134>1 2026-11-26T10:15:30+03:00 hana1 HDB_HXE 1 - - "+strings.ReplaceAll(l, "\n", "#012"))
		}
		add("hana", "hana-syslog-"+f, wire, true, false)
	}
	// MySQL family
	add("mysql:MariaDB", "mariadb-file", dxFile(t, "mysql/mariadb-file.txt"), false, true)
	add("mysql:MariaDB", "mariadb-3164", dxFile(t, "mysql/mariadb-syslog-3164.txt"), true, false)
	add("mysql:MariaDB", "mariadb-5424", dxFile(t, "mysql/mariadb-syslog-5424.txt"), true, false)
	add("mysql:Percona", "percona80-file", dxFile(t, "mysql/percona80-json-file.txt"), false, true)
	add("mysql:Percona", "percona80-3164", dxFile(t, "mysql/percona80-json-syslog-3164.txt"), true, false)
	add("mysql:Percona", "percona80-5424", dxFile(t, "mysql/percona80-json-syslog-5424.txt"), true, false)
	for _, f := range []string{"percona84-filter-json.txt", "percona84-filter-json-unixtime.txt"} {
		add("mysql:MySQL", f, filterRecords(dxFile(t, "mysql/"+f)), false, true)
	}
	for i, l := range dxFile(t, "mysql/filebeat-envelopes.ndjson") {
		c = append(c, dxItem{owner: "mysql", name: fmt.Sprintf("mysql-envelope#%d", i+1), line: l, env: []byte(l), file: true})
	}
	// ClickHouse export rows
	add("clickhouse", "clickhouse-export", dxFile(t, "clickhouse/audit-export.jsonl"), false, true)
	// SQL Server export rows + Winlogbeat envelopes
	add("mssql", "mssql-export", dxFile(t, "mssql/export-main.jsonl"), false, true)
	add("mssql", "mssql-export-bc", dxFile(t, "mssql/export-bc.jsonl"), false, true)
	for i, l := range dxFile(t, "mssql/winlog-main.jsonl") {
		c = append(c, dxItem{owner: "mssql", name: fmt.Sprintf("mssql-winlog#%d", i+1), line: l, env: []byte(l), file: true})
	}
	// Oracle: syslog wire (unified + traditional), export rows
	for _, f := range []string{"syslog-3164.log", "syslog-5424.log", "syslog-5424-forwarded-tcp.log", "traditional-documented.log", "traditional-documented-5424.log"} {
		add("oracle", "oracle-"+f, dxFile(t, "oracle/"+f), true, false)
	}
	add("oracle", "oracle-export", dxFile(t, "oracle/export-main.jsonl"), false, true)
	// 2.0.115 real fixtures: traditional audit trail export, 18c/21c SYSDBA and audit_trail=OS syslog lines, Windows SQL Server rows
	for _, f := range []string{"export-21c-unified.jsonl", "export-21c-traditional.jsonl", "export-18c-unified.jsonl", "export-18c-traditional.jsonl", "export-11g-traditional.jsonl", "export-23ai-unified.jsonl"} {
		add("oracle", "oracle-"+f, dxFile(t, "oracle/"+f), false, true)
	}
	for sec, lines := range oracleSections(t, "testdata/oracle/xe21-syslog-samples.txt") {
		if sec == "3164" || strings.HasPrefix(sec, "TRAD") {
			add("oracle", "oracle-xe21-"+sec, lines, true, false)
		}
	}
	add("mssql", "mssql-windows-export", dxFile(t, "mssql/export-windows-real.jsonl"), false, true)
	// other products' lines
	add("mongodb", "mongo", []string{mongoInsertAudit}, false, true)
	add("couchbase", "couchbase", []string{couchbaseSelectAudit, couchbaseAuthFailAudit}, false, true)
	add("slowlog", "mysql-slow", []string{mysql80SlowBlock, mariaSlowBlock}, false, true)
	add("none", "negatives", []string{
		`LEEF:1.0|IBM|Guardium|11|x|dbUser=a`,
		`LEEF:2.0|IBM|Guardium|11.5|Unified Audit|x=1`,
		`LEEF:2.0|IBM|Guardium|11|Login|devTime=Nov 26 2026 10:15:30	usrName=x`,
		`<134>1 2026-11-26T15:44:12Z h qs-tls-check - - - hello`,
		`<13>Nov 26 10:00:00 host myapp[1]: Accepted publickey for root from 192.0.2.1 port 22`,
		`Nov 26 10:00:00 host kernel: eth0 up`,
		`{"level":"info","msg":"hello","ts":1795718557}`,
		`{"audit_record":{"name":"Connect"}}`,
		`{"event_time_microseconds":1,"query_id":"x"}`,
		`{"event_time":"2026-11-26T18:32:52.4505386","action_id":"AUSC"}`,
		`{"EVENT_TIMESTAMP_UTC":"2026-11-26T18:51:48.839496","DBUSERNAME":"X"}`,
		`2026-11-26 10:15:30.123456;indexserver;h;x`,
		`plain text line`, `{`, `}`,
	}, false, false)
	// bare "[" / "]" / "," are the array brackets of the audit_log_filter file: noise of the MySQL family on the Filebeat path (TestSelfManagedBareBrackets)
	return c
}

// dxClaim: which engine ended up with the result (drop ids are attributed through the built-in drop counters).
func dxClaim(r RawLog, drops map[dropKey]int64) string {
	if r.metric != nil {
		return "slowlog"
	}
	if r.Ignored {
		var ids []string
		for k := range drops {
			ids = append(ids, k.Rule)
		}
		sort.Strings(ids)
		if len(ids) != 1 {
			return "skip?" + strings.Join(ids, ",")
		}
		switch id := ids[0]; {
		case id == "postgres_server_log":
			return "pg"
		case strings.HasPrefix(id, "hana_"):
			return "hana"
		case strings.HasPrefix(id, "mysql_"):
			return "mysql"
		case strings.HasPrefix(id, "clickhouse_"):
			return "clickhouse"
		case strings.HasPrefix(id, "mssql_"):
			return "mssql"
		case strings.HasPrefix(id, "oracle_"):
			return "oracle"
		default:
			return "skip?" + id
		}
	}
	if !r.IsParsed {
		return "none"
	}
	switch r.ServerType {
	case "POSTGRESQL":
		return "pg"
	case "HANA":
		return "hana"
	case "MYSQL":
		return "mysql:" + r.Vendor
	case "CLICKHOUSE":
		return "clickhouse"
	case "MS SQL SERVER":
		return "mssql"
	case "ORACLE":
		return "oracle"
	case "MONGODB":
		return "mongodb"
	case "COUCHBASE":
		return "couchbase"
	}
	return "other:" + r.ServerType + "/" + r.Vendor
}

func dxEngine(owner string) string { return strings.SplitN(owner, ":", 2)[0] }

func dxSameEngine(claim, owner string) bool {
	if owner == "none" {
		return claim == "none"
	}
	if claim == owner {
		return true
	}
	// a built-in drop attributes to the family, not the product; "mysql:MySQL" (filter component) etc. are one engine
	return dxEngine(claim) == dxEngine(owner) && (!strings.Contains(claim, ":") || !strings.Contains(owner, ":"))
}

func dxSyslog(t *testing.T, w *IngestionWorker, payload string) (RawLog, string) {
	t.Helper()
	takeDrops()
	b, _ := json.Marshal(map[string]any{"host": "172.31.14.5", "is_parsed": false, "db_user": "unknown", "raw_payload": payload})
	batch := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: b, Offset: 5})
	if len(batch) != 1 {
		t.Fatalf("batch of %d for %.80q", len(batch), payload)
	}
	return batch[0], dxClaim(batch[0], takeDrops())
}

func dxFilebeat(t *testing.T, env []byte) (RawLog, string) {
	t.Helper()
	takeDrops()
	r, ok := tryDecodeFilebeat(env)
	if !ok {
		t.Fatalf("envelope not accepted: %.120s", env)
	}
	return r, dxClaim(r, takeDrops())
}

func TestSelfManagedDispatchExclusivity(t *testing.T) {
	oracleReset(t)
	w := &IngestionWorker{filebeatEnabled: true} // not isolated: built-in drops are counted, so skips can be attributed
	corpus := dxCorpus(t)
	counts := map[string]int{}
	for _, it := range corpus {
		counts[it.owner]++
		// ---- Filebeat path
		if it.env != nil {
			_, got := dxFilebeat(t, it.env)
			if it.file && !dxSameEngine(got, it.owner) {
				t.Errorf("%s: filebeat envelope claimed by %q, want %q", it.name, got, it.owner)
			}
		} else {
			_, got := dxFilebeat(t, dxEnvelope(t, it.line))
			switch {
			case it.file && !dxSameEngine(got, it.owner):
				t.Errorf("%s: filebeat claimed by %q, want %q: %.100s", it.name, got, it.owner, it.line)
			case !it.file && got != "none" && !dxSameEngine(got, it.owner):
				t.Errorf("%s: foreign filebeat claim %q (owner %q): %.100s", it.name, got, it.owner, it.line)
			}
			// ---- syslog path: wire lines as they are, file lines wrapped by rsyslog (imfile)
			payload := it.line
			wrapped := false
			if !strings.HasPrefix(it.line, "<") {
				payload = "<134>1 2026-11-26T15:44:12+03:00 db1.example.com app 1 - - " + strings.ReplaceAll(it.line, "\n", "#012")
				wrapped = true
			}
			_, got = dxSyslog(t, w, payload)
			switch {
			case it.syslog && !wrapped && got == "none" && len(it.line) > 8000: // rsyslog 8 KiB cut: invalid record stays visible by design
			case it.syslog && !wrapped && !dxSameEngine(got, it.owner):
				t.Errorf("%s: syslog claimed by %q, want %q: %.100s", it.name, got, it.owner, it.line)
			case !it.syslog && got != "none" && !dxSameEngine(got, it.owner):
				t.Errorf("%s: foreign syslog claim %q (owner %q): %.100s", it.name, got, it.owner, it.line)
			case it.owner == "none" && got != "none":
				t.Errorf("%s: unowned line claimed by %q: %.100s", it.name, got, it.line)
			}
		}
	}
	for _, e := range []string{"pg", "hana", "mysql:MariaDB", "mysql:Percona", "mysql:MySQL", "clickhouse", "mssql", "oracle", "mongodb", "couchbase", "slowlog", "none"} {
		if counts[e] == 0 {
			t.Errorf("corpus has no lines for %s", e)
		}
	}
	t.Logf("corpus lines per owner: %v", counts)
}

// A message Vector already parsed (is_parsed=true: Guardium LEEF/JSON, a taught rule) must never reach any self-managed recogniser.
func TestSelfManagedHooksIgnoreVectorParsed(t *testing.T) {
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	for _, line := range []string{smAudit, "<134>1 2026-11-26T15:44:12Z h Oracle - - -  Unified Audit[1]: x", `LEEF:1.0|IBM|Guardium|11|x|dbUser=a`} {
		b, _ := json.Marshal(map[string]any{"host": "172.31.14.5", "is_parsed": true, "db_user": "alice", "vendor": "Guardium", "server_type": "GUARDIUM", "raw_payload": line})
		batch := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: b, Offset: 1})
		if len(batch) != 1 || batch[0].Vendor != "Guardium" || batch[0].DbUser != "alice" {
			t.Errorf("Vector-parsed message was touched: %+v", batch)
		}
	}
}

// Cross-matrix: each recogniser called DIRECTLY on every fixture line (all engines, every form) accepts (event or skip) only its own engine's lines.
func TestSelfManagedRecognisersCrossMatrix(t *testing.T) {
	oracleReset(t)
	type rec struct {
		engine string
		fn     func(line string) bool
	}
	recs := []rec{
		{"pg", func(l string) bool { _, k := parseSelfManagedPostgresLine(l); return k != pgServerUnknown }},
		{"pg", func(l string) bool { _, k := parsePostgresSyslog(l, "192.0.2.9"); return k != pgServerUnknown }},
		{"hana", func(l string) bool { _, k := parseSelfManagedHanaLine(l, nil); return k != pgServerUnknown }},
		{"hana", func(l string) bool { _, k := parseHanaSyslog(l, "192.0.2.9"); return k != pgServerUnknown }},
		{"hana", func(l string) bool { _, ok := parseHanaExportRow(l, "h"); return ok }},
		{"mysql", func(l string) bool { _, k := parseMySQLSelfManagedLine(l, nil); return k != pgServerUnknown }},
		{"mysql", func(l string) bool { _, k := parseMySQLSyslog(l, "192.0.2.9"); return k != pgServerUnknown }},
		{"clickhouse", func(l string) bool { _, k := parseClickHouseAuditRow(l, nil); return k != pgServerUnknown }},
		{"mssql", func(l string) bool {
			var sn map[string]json.RawMessage
			var r RawLog
			return json.Unmarshal([]byte(l), &sn) == nil && looksLikeMSSQLExport(sn) && mapMSSQLExport(l, "h", &r) != mssqlUnknown
		}},
		{"mssql", func(l string) bool { var r RawLog; return mapMSSQLWinlog(l, "h", &r) != mssqlUnknown }},
		{"oracle", func(l string) bool { _, k := parseOracleSyslogLine(l, ""); return k != oracleUnknown }},
		{"oracle", func(l string) bool { _, k := parseOracleSyslog(l, "192.0.2.9"); return k != oracleUnknown }},
		{"oracle", func(l string) bool {
			var sn map[string]json.RawMessage
			var r RawLog
			return json.Unmarshal([]byte(l), &sn) == nil && looksLikeOracleExport(sn) && mapOracleExport(l, "h", &r) != oracleUnknown
		}},
	}
	n := 0
	for _, it := range dxCorpus(t) {
		if it.env != nil {
			continue // envelopes are not bare lines; covered by the exclusivity test
		}
		forms := []string{it.line, "<134>1 2026-11-26T15:44:12+03:00 h app 1 - - " + strings.ReplaceAll(it.line, "\n", "#012")}
		for _, form := range forms {
			for _, r := range recs {
				n++
				if r.fn(form) && (it.owner == "none" || r.engine != dxEngine(it.owner)) {
					t.Errorf("%s recogniser accepted %s line %s: %.110s", r.engine, it.owner, it.name, form)
				}
			}
		}
	}
	// the Winlogbeat message text itself belongs to SQL Server only
	for _, it := range dxCorpus(t) {
		if it.env == nil || it.owner != "mssql" {
			continue
		}
		var m struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(it.env, &m) != nil || m.Message == "" {
			continue
		}
		for _, r := range recs {
			if r.engine != "mssql" && r.fn(m.Message) {
				t.Errorf("%s recogniser accepted a SQL Server Winlogbeat message (%s)", r.engine, it.name)
			}
		}
	}
	t.Logf("%d recogniser/line combinations checked", n)
}

// Recognition is reachable on the syslog path for exactly the engines that document it; JSON rows of export-job engines sent over syslog stay in
// the unparsed queue (no engine claims them), and none is swallowed as a parsed foreign event.
func TestSelfManagedExportRowsOverSyslogStayUnclaimed(t *testing.T) {
	oracleReset(t)
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	for _, f := range []string{"mssql/export-main.jsonl", "clickhouse/audit-export.jsonl", "oracle/export-main.jsonl"} {
		for i, l := range dxFile(t, f) {
			for _, payload := range []string{l, "<134>1 2026-11-26T15:44:12Z db1 app 1 - - " + l, "<134>Nov 26 15:44:12 db1 app: " + l} {
				if r, got := dxSyslog(t, w, payload); r.IsParsed || got != "none" {
					t.Fatalf("%s #%d over syslog was claimed by %q (%+v)", f, i+1, got, r)
				}
			}
		}
	}
}

// Bare "[" / "]" / "," lines are the audit_log_filter array brackets: MySQL-family noise on the Filebeat path (counted, not stored); on the syslog path
// they are another source's line and stay visible.
func TestSelfManagedBareBrackets(t *testing.T) {
	w := &IngestionWorker{filebeatEnabled: true}
	for _, l := range []string{"[", "]", ","} {
		if _, got := dxFilebeat(t, dxEnvelope(t, l)); got != "mysql" {
			t.Errorf("filebeat %q claimed by %q", l, got)
		}
		for _, p := range []string{"<134>1 2026-11-26T15:44:12Z h app 1 - - " + l, "<134>Nov 26 15:44:12 h app: " + l} {
			if _, got := dxSyslog(t, w, p); got != "none" {
				t.Errorf("syslog %q claimed by %q", p, got)
			}
		}
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
)

// REAL SAP HANA 2.00.088 captures (docs/testing/2.0.115/hana-real.md, hana-fixes.md): the same deterministic workload (1,064 audited events from the
// rig's python client) was run once per trail type; HANA's own SYS.AUDIT_LOG (CSTABLE) counted it per (policy, action, status). The syslog capture is what
// rsyslog forwards (RSYSLOG_SyslogProtocol23Format), the CSV capture is HANA's CSVTEXTFILE trail, the export rows are what
// tools/audit-export/hana/qs-hana-audit-export.sh wrote. Host names / IPs are scrubbed (192.0.2.x, hanahost).

func hanaGz(t *testing.T, name string) []string {
	t.Helper()
	f, err := os.Open("testdata/hana/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// HANA's own count (SELECT policy, action, status, COUNT(*) FROM SYS.AUDIT_LOG, application = the rig client): 1,064 rows.
var hanaTruth = map[string]int{
	"MandatoryAuditPolicy|AUDIT CONFIGURATION CHANGE|SUCCESSFUL": 1, "MandatoryAuditPolicy|CREATE AUDIT POLICY|SUCCESSFUL": 1,
	"MandatoryAuditPolicy|DISABLE AUDIT POLICY|SUCCESSFUL": 1, "MandatoryAuditPolicy|DROP AUDIT POLICY|SUCCESSFUL": 1, "MandatoryAuditPolicy|ENABLE AUDIT POLICY|SUCCESSFUL": 1,
	"QS_CONFIG|SYSTEM CONFIGURATION CHANGE|SUCCESSFUL": 1,
	"QS_DATA|DELETE|SUCCESSFUL":                        3, "QS_DATA|INSERT|SUCCESSFUL": 6, "QS_DATA|INSERT|UNSUCCESSFUL": 1, "QS_DATA|SELECT|SUCCESSFUL": 1009,
	"QS_DATA|SELECT|UNSUCCESSFUL": 1, "QS_DATA|UPDATE|SUCCESSFUL": 1,
	"QS_DDL|ALTER TABLE|SUCCESSFUL": 1, "QS_DDL|CREATE TABLE|SUCCESSFUL": 1, "QS_DDL|DROP SCHEMA|SUCCESSFUL": 1, "QS_DDL|DROP TABLE|SUCCESSFUL": 1,
	"QS_FAIL|CONNECT|UNSUCCESSFUL":         8,
	"QS_GRANTS|GRANT PRIVILEGE|SUCCESSFUL": 1, "QS_GRANTS|GRANT ROLE|SUCCESSFUL": 1, "QS_GRANTS|REVOKE PRIVILEGE|SUCCESSFUL": 1, "QS_GRANTS|REVOKE ROLE|SUCCESSFUL": 1,
	"QS_KILL|DISCONNECT SESSION|SUCCESSFUL": 1,
	"QS_LOGON|CONNECT|SUCCESSFUL":           7, "QS_LOGON|CONNECT|UNSUCCESSFUL": 8,
	"QS_USERS|ALTER USER|SUCCESSFUL": 1, "QS_USERS|CREATE ROLE|SUCCESSFUL": 1, "QS_USERS|CREATE USER|SUCCESSFUL": 1, "QS_USERS|DROP ROLE|SUCCESSFUL": 1, "QS_USERS|DROP USER|SUCCESSFUL": 1,
}

const hanaTruthTotal = 1064

type hanaOut struct {
	ev    []RawLog
	kinds map[string]int // policy|request type|category|verb|status as the PARSED event reports them
}

// hanaTally runs every capture line through parse and counts events by the key the event itself carries (policy from additional info, action from the
// event, status from Succeeded) and fails on any unrecognised line.
func hanaTally(t *testing.T, lines []string, parse func(string) (RawLog, bool)) hanaOut {
	t.Helper()
	o := hanaOut{kinds: map[string]int{}}
	for i, l := range lines {
		r, ok := parse(l)
		if !ok {
			t.Fatalf("line %d not recognised: %.200s", i+1, l)
		}
		info := hanaInfo(t, r)
		st := "SUCCESSFUL"
		if r.Succeeded == "FALSE" {
			st = "UNSUCCESSFUL"
		}
		o.kinds[info["hana_policy"]+"|"+r.RequestType+"|"+r.QueryCategory+"|"+r.Verb+"|"+st]++
		o.ev = append(o.ev, r)
	}
	return o
}

func hanaSyslogParse(l string) (RawLog, bool) {
	r, k := parseHanaSyslog(l, "192.0.2.9")
	return r, k == pgServerEvent
}

func hanaCSVParse(l string) (RawLog, bool) {
	// Filebeat text path with event.timezone +03:00 (the host zone of the capture)
	r, ok := tryDecodeFilebeat(dxEnvelopeAt(t0, l, 1, "/hana/trace/audit.csv"))
	return r, ok && r.IsParsed && !r.Ignored && r.ServerType == "HANA"
}

func hanaExportParse(l string) (RawLog, bool) {
	r, ok := tryDecodeFilebeat(dxEnvelopeAt(t0, l, 1, "/var/log/qubesight/hana-audit.jsonl"))
	return r, ok && r.IsParsed && !r.Ignored && r.ServerType == "HANA"
}

var t0 *testing.T

func TestHanaRealRunsMatchHanaCount(t *testing.T) {
	t0 = t
	paths := []struct {
		name  string
		lines []string
		parse func(string) (RawLog, bool)
		skip  int // lines of the capture that are not part of the workload
	}{
		{"syslog", hanaGz(t, "real-run-syslog.log.gz"), hanaSyslogParse, 0},
		{"csv", hanaGz(t, "real-run-csv.csv.gz"), hanaCSVParse, 1}, // the first CSV line is a stray hdbsql login made before the run
		{"export", hanaGz(t, "real-run-export.jsonl.gz"), hanaExportParse, 0},
	}
	var base map[string]int
	for _, p := range paths {
		lines := p.lines[p.skip:]
		if len(lines) != hanaTruthTotal {
			t.Fatalf("%s: capture has %d events, HANA counted %d", p.name, len(lines), hanaTruthTotal)
		}
		o := hanaTally(t, lines, p.parse)
		if len(o.ev) != hanaTruthTotal {
			t.Errorf("%s: %d events parsed, want %d", p.name, len(o.ev), hanaTruthTotal)
		}
		// kinds per the parsed events must be the same on all three paths
		if base == nil {
			base = o.kinds
		} else {
			for k, v := range base {
				if o.kinds[k] != v {
					t.Errorf("%s: kind %q = %d, syslog path = %d", p.name, k, o.kinds[k], v)
				}
			}
			if len(o.kinds) != len(base) {
				t.Errorf("%s: %d kinds, syslog path %d", p.name, len(o.kinds), len(base))
			}
		}
		// the same counts, derived from HANA's own policy/action/status columns of the capture (independent of the parser)
		raw := hanaRawKinds(t, p.name, lines)
		if len(raw) != len(hanaTruth) {
			t.Errorf("%s: %d raw kinds, HANA has %d: %v", p.name, len(raw), len(hanaTruth), raw)
		}
		for k, v := range hanaTruth {
			if raw[k] != v {
				t.Errorf("%s: raw kind %q = %d, HANA counted %d", p.name, k, raw[k], v)
			}
		}
		// request types: 23 logins (7 ok + 8 failed twice) are SESSION_CONNECT, everything else is a statement/admin event
		rt := map[string]int{}
		for _, e := range o.ev {
			rt[e.RequestType+"/"+e.Succeeded]++
			if e.Vendor != "SAP" || e.Product != "SAP HANA" || e.ServerType != "HANA" || e.DbProtocol != "hana" || !e.IsParsed || e.ClientIp != "192.0.2.4" {
				t.Fatalf("%s: wrong identity fields: %+v", p.name, e)
			}
		}
		if rt["SESSION_CONNECT/TRUE"] != 7 || rt["SESSION_CONNECT/FALSE"] != 16 || rt["DB_SQL/FALSE"] != 2 || rt["DB_SQL/TRUE"] != hanaTruthTotal-23-2 {
			t.Errorf("%s: request types %v", p.name, rt)
		}
		// failed logins carry the attempted user and the real error text; the alert key is the user
		for _, e := range o.ev {
			if e.RequestType == "SESSION_CONNECT" && e.Succeeded == "FALSE" {
				if e.DbUser == "" || (e.DbUser != "QS_APP" && e.DbUser != "QS_GHOST" && e.DbUser != "SYSTEM") || e.Verb != "FAILED_CONNECT" || !strings.Contains(e.Error, "Authentication failed") {
					t.Fatalf("%s: failed login: %+v", p.name, e)
				}
			}
		}
	}
}

// hanaRawKinds counts policy|action|status straight from the capture's own columns.
func hanaRawKinds(t *testing.T, path string, lines []string) map[string]int {
	t.Helper()
	m := map[string]int{}
	for _, l := range lines {
		var pol, act, st string
		switch path {
		case "export":
			var o map[string]any
			if err := json.Unmarshal([]byte(l), &o); err != nil {
				t.Fatal(err)
			}
			pol, act, st = o["AUDIT_POLICY_NAME"].(string), o["EVENT_ACTION"].(string), o["EVENT_STATUS"].(string)
		default:
			s := strings.TrimLeft(l, " ")
			if path == "syslog" {
				i := strings.Index(s, "Z;") // end of the record's own time stamp (the header has none of these)
				s = s[strings.LastIndex(s[:i], " ")+1:]
			}
			f, _ := hanaSplit(s)
			if path == "syslog" {
				pol, act, st = f[11], f[13], f[21]
			} else {
				pol, act, st = f[10], f[12], f[20]
			}
		}
		m[pol+"|"+act+"|"+st]++
	}
	return m
}

func TestHanaRealFieldsOfEachKind(t *testing.T) {
	t0 = t
	find := func(lines []string, parse func(string) (RawLog, bool), pred func(RawLog) bool) RawLog {
		for _, l := range lines {
			if r, ok := parse(l); ok && pred(r) {
				return r
			}
		}
		_, _, line, _ := runtime.Caller(1)
		t.Fatalf("no such event (caller line %d)", line)
		return RawLog{}
	}
	isAct := func(a string) func(RawLog) bool {
		return func(r RawLog) bool { return strings.HasSuffix(r.RuleDescription, a) && r.Succeeded == "TRUE" }
	}
	sys := hanaGz(t, "real-run-syslog.log.gz")
	csv := hanaGz(t, "real-run-csv.csv.gz")
	exp := hanaGz(t, "real-run-export.jsonl.gz")

	// successful login, three paths
	for name, e := range map[string]RawLog{
		"syslog": find(sys, hanaSyslogParse, func(r RawLog) bool { return r.RequestType == "SESSION_CONNECT" && r.Succeeded == "TRUE" }),
		"csv":    find(csv[1:], hanaCSVParse, func(r RawLog) bool { return r.RequestType == "SESSION_CONNECT" && r.Succeeded == "TRUE" }),
		"export": find(exp, hanaExportParse, func(r RawLog) bool { return r.RequestType == "SESSION_CONNECT" && r.Succeeded == "TRUE" }),
	} {
		if e.Verb != "CONNECT" || e.QueryCategory != "AUTH" || e.DbUser != "QS_APP" || e.ClientIp != "192.0.2.4" || e.ServerHostname != "hanahost" || e.ServiceName != "indexserver" ||
			e.ServerPort != "39040" || e.SessionId == "" || e.SourceProgram != "python" {
			t.Errorf("%s login: %+v", name, e)
		}
	}
	// P3: the time. syslog: record 12:06:56.232508Z (host-local, literal Z) + header +03:00 -> 09:06:56.232 UTC
	if e := find(sys, hanaSyslogParse, func(r RawLog) bool { return r.RequestType == "SESSION_CONNECT" }); e.SqlTimestamp != "2026-11-27 09:06:56.232" || strings.Contains(e.AdditionalInfo, "qs_time_zone_assumed") {
		t.Errorf("syslog time: %s %s", e.SqlTimestamp, e.AdditionalInfo)
	}
	// csv: whole seconds, no zone; Filebeat event.timezone +03:00 -> 09:07:35
	if e := find(csv[1:], hanaCSVParse, func(r RawLog) bool { return r.RequestType == "SESSION_CONNECT" }); e.SqlTimestamp != "2026-11-27 09:07:35.000" || strings.Contains(e.AdditionalInfo, "qs_time_zone_assumed") {
		t.Errorf("csv time: %s %s", e.SqlTimestamp, e.AdditionalInfo)
	}
	// export: HANA's own offset in the row -> 09:08:37.166 (TIMESTAMP 12:08:37.1670340 minus 10800 s)
	if e := find(exp, hanaExportParse, func(r RawLog) bool { return r.RequestType == "SESSION_CONNECT" }); !strings.HasPrefix(e.SqlTimestamp, "2026-11-27 09:08:37.1") || strings.Contains(e.AdditionalInfo, "qs_time_zone_assumed") {
		t.Errorf("export time: %s %s", e.SqlTimestamp, e.AdditionalInfo)
	}
	// without any transport offset the stamp is taken as UTC and tagged
	r, k := parseSelfManagedHanaLine(strings.TrimLeft(strings.SplitN(sys[0], "-  ", 2)[1], " "), nil)
	if k != pgServerEvent || r.SqlTimestamp != "2026-11-27 12:06:56.232" || hanaInfo(t, r)["qs_time_zone_assumed"] != "true" {
		t.Errorf("assumed UTC: %v %s %s", k, r.SqlTimestamp, r.AdditionalInfo)
	}
	// header Z = known UTC, not assumed
	r, _ = parseHanaSyslog(strings.Replace(sys[0], "+03:00", "Z", 1), "")
	if r.SqlTimestamp != "2026-11-27 12:06:56.232" || hanaInfo(t, r)["qs_time_zone_assumed"] != "" {
		t.Errorf("header Z: %s %s", r.SqlTimestamp, r.AdditionalInfo)
	}

	// statements: SELECT, DML, DDL, DCL, config change, policy changes, kill
	sel := find(sys, hanaSyslogParse, func(r RawLog) bool {
		return r.Verb == "SELECT" && strings.Contains(r.SqlQuery, "QS_TEST.T1") && r.Succeeded == "TRUE"
	})
	if sel.RequestType != "DB_SQL" || sel.Objects != "QS_TEST.T1" || sel.DbUser != "QS_APP" || hanaInfo(t, sel)["hana_policy"] != "QS_DATA" {
		t.Errorf("select: %+v", sel)
	}
	if e := find(sys, hanaSyslogParse, isAct("CREATE TABLE")); e.QueryCategory != "DDL" || e.Objects != "QS_TEST.T2" {
		t.Errorf("ddl: %+v", e)
	}
	g := find(sys, hanaSyslogParse, isAct("GRANT PRIVILEGE"))
	if gi := hanaInfo(t, g); g.QueryCategory != "DCL" || gi["hana_privilege"] != "SELECT" || gi["hana_target_user"] != "QS_VICTIM" || g.DbUser != "SYSTEM" {
		t.Errorf("grant: %+v %v", g, gi)
	}
	c := find(sys, hanaSyslogParse, func(r RawLog) bool { return r.ObjectType == "PARAMETER" && r.Succeeded == "TRUE" })
	if ci := hanaInfo(t, c); c.QueryCategory != "ADMIN" || c.Objects != "sql.plan_cache_size" || ci["hana_new_value"] != "2147483648" {
		t.Errorf("config: %+v %v", c, hanaInfo(t, c))
	}
	if e := find(sys, hanaSyslogParse, func(r RawLog) bool { return r.SqlQuery == "ALTER AUDIT POLICY qs_data DISABLE" }); e.QueryCategory != "ADMIN" || hanaInfo(t, e)["hana_policy"] != "MandatoryAuditPolicy" {
		t.Errorf("audit off: %+v", e)
	}
	// P6: DISCONNECT SESSION is an admin statement with its text
	if e := find(sys, hanaSyslogParse, isAct("DISCONNECT SESSION")); e.RequestType != "DB_SQL" || e.QueryCategory != "ADMIN" || !strings.HasPrefix(e.SqlQuery, "ALTER SYSTEM DISCONNECT SESSION '") {
		t.Errorf("disconnect session: %+v", e)
	}
	// SQL error on a statement: HANA writes no error text for a failed statement (unsuccessful, empty comment)
	f := find(sys, hanaSyslogParse, func(r RawLog) bool { return r.Succeeded == "FALSE" && r.RequestType == "DB_SQL" && r.Verb == "INSERT" })
	if f.Error == "" || !strings.Contains(f.SqlQuery, "duplicate key") {
		t.Errorf("failed insert: %+v", f)
	}
	// multi-line statement with Turkish characters: HANA removes the newlines itself; text, quotes and semicolons arrive intact
	m := find(sys, hanaSyslogParse, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "ünlü") })
	if !strings.Contains(m.SqlQuery, `Çalışan; "ğüşiöÇ" it''s; ünlü İĞÜŞÖÇ`) || !strings.Contains(m.SqlQuery, "second line; with ; semicolon") {
		t.Errorf("turkish: %q", m.SqlQuery)
	}
	// long statements (10 KiB, 60 KB) keep the session id after them (not shifted)
	var long int
	for _, l := range sys {
		if len(l) > 50000 {
			e, ok := hanaSyslogParse(l)
			if !ok || len(e.SqlQuery) < 60000 || e.SessionId == "" || hanaInfo(t, e)["qs_statement_truncated"] != "" {
				t.Fatalf("60 KB statement: %v %d", ok, len(e.SqlQuery))
			}
			long++
		}
	}
	if long != 1 {
		t.Errorf("60 KB statements: %d", long)
	}
	// same events from the CSV: CSV has no database name (the SID is used), time is whole seconds
	ce := find(csv[1:], hanaCSVParse, func(r RawLog) bool { return strings.Contains(r.SqlQuery, "ünlü") })
	if ce.SqlQuery != m.SqlQuery || ce.DbName != "HXE" || ce.QueryCategory != m.QueryCategory {
		t.Errorf("csv statement: %q db %q", ce.SqlQuery, ce.DbName)
	}
	// export: the failed login's attempted user comes from GRANTEE; the system id / database name from the job
	xf := find(exp, hanaExportParse, func(r RawLog) bool { return r.Succeeded == "FALSE" && r.DbUser == "QS_GHOST" })
	if xf.Verb != "FAILED_CONNECT" || xf.DbName != "HXE" || xf.ServerHostname != "hanahost" || hanaInfo(t, xf)["hana_trail"] != "CSTABLE" || xf.SequenceOrOffset == "" {
		t.Errorf("export failed login: %+v", xf)
	}
}

// P6: DROP USER is written twice by HANA (DCL "DROP USER" and the side-effect "DROP SCHEMA" record with the same statement). Both stay (no invented dedupe),
// but only the DCL record carries the user command, so the privilege/account-change alert counts ONE statement.
func TestHanaDropUserCountsOnce(t *testing.T) {
	for name, parse := range map[string]func(string) (RawLog, bool){"syslog": hanaSyslogParse} {
		var dcl, ddl []RawLog
		for _, l := range hanaGz(t, "real-run-syslog.log.gz") {
			if !strings.Contains(l, "QS_TMP") {
				continue
			}
			e, ok := parse(l)
			if !ok {
				continue
			}
			up := strings.ToUpper(e.SqlQuery)
			if strings.HasPrefix(up, "DROP USER") {
				dcl = append(dcl, e)
			}
			if strings.HasPrefix(up, "DROP SCHEMA") {
				ddl = append(ddl, e)
			}
		}
		if len(dcl) != 1 || dcl[0].QueryCategory != "DCL" || len(ddl) != 1 || ddl[0].QueryCategory != "DDL" || hanaInfo(t, ddl[0])["hana_statement"] != "DROP USER QS_TMP" {
			t.Errorf("%s: dcl %d ddl %d %+v", name, len(dcl), len(ddl), ddl)
		}
	}
}

// P7: CSV lines have 1-second stamps; identical statements in one second are byte-identical lines. Their identity comes from the file position, so they
// stay distinct events, while the same line re-sent (same offset) is the same event.
func TestHanaCSVIdenticalLinesStayDistinct(t *testing.T) {
	t0 = t
	csv := hanaGz(t, "real-run-csv.csv.gz")
	seen := map[string][]int{}
	for i, l := range csv {
		seen[l] = append(seen[l], i)
	}
	groups, widest := 0, 0
	for _, idx := range seen {
		if len(idx) > 1 {
			groups++
			if len(idx) > widest {
				widest = len(idx)
			}
		}
	}
	if groups == 0 || widest < 5 {
		t.Fatalf("fixture lacks the 5-identical lines (groups %d, widest %d)", groups, widest)
	}
	ids := map[string]int{}
	for i, l := range csv[1:] {
		r, ok := tryDecodeFilebeat(dxEnvelopeAt(t, l, 1000+i*100, "/hana/trace/audit.csv"))
		if !ok || !r.IsParsed {
			t.Fatalf("line %d", i)
		}
		ids[idOf(t, r)]++
	}
	if len(ids) != len(csv)-1 {
		t.Errorf("%d CSV lines gave %d distinct event ids", len(csv)-1, len(ids))
	}
	// a redelivery of the same line at the same position keeps its identity
	var l string
	for ln, idx := range seen {
		if len(idx) == 5 {
			l = ln
		}
	}
	a, _ := tryDecodeFilebeat(dxEnvelopeAt(t, l, 4242, "/hana/trace/audit.csv"))
	b, _ := tryDecodeFilebeat(dxEnvelopeAt(t, l, 4242, "/hana/trace/audit.csv"))
	if idOf(t, a) != idOf(t, b) {
		t.Error("re-sent line changed identity")
	}
}

// Export rows: identity from the row's own keys; an overlap (the same row shipped twice, even at another file offset) is ONE event, two rows that differ only
// in QS_ROW_ORDINAL (same TIMESTAMP) are TWO.
func TestHanaExportIdentity(t *testing.T) {
	t0 = t
	exp := hanaGz(t, "real-run-export.jsonl.gz")
	ids := map[string]int{}
	for i, l := range exp {
		r, ok := tryDecodeFilebeat(dxEnvelopeAt(t, l, 10+i, "/var/log/qubesight/hana-audit.jsonl"))
		if !ok || !r.IsParsed || r.SequenceOrOffset == "" {
			t.Fatalf("row %d: %v", i, ok)
		}
		ids[idOf(t, r)]++
	}
	if len(ids) != len(exp) {
		t.Errorf("%d rows gave %d event ids", len(exp), len(ids))
	}
	a, _ := tryDecodeFilebeat(dxEnvelopeAt(t, exp[7], 111, "/var/log/qubesight/hana-audit.jsonl"))
	b, _ := tryDecodeFilebeat(dxEnvelopeAt(t, exp[7], 999999, "/var/log/qubesight/hana-audit.jsonl.1"))
	if idOf(t, a) != idOf(t, b) {
		t.Error("an overlapped row must keep its identity")
	}
	// same TIMESTAMP, different ordinal
	var pair []string
	for i := 1; i < len(exp); i++ {
		var x, y map[string]any
		_ = json.Unmarshal([]byte(exp[i-1]), &x)
		_ = json.Unmarshal([]byte(exp[i]), &y)
		if x["TIMESTAMP"] == y["TIMESTAMP"] && x["QS_ROW_ORDINAL"] != y["QS_ROW_ORDINAL"] {
			pair = []string{exp[i-1], exp[i]}
			break
		}
	}
	if pair == nil {
		t.Fatal("no same-TIMESTAMP pair in the fixture")
	}
	p0, _ := tryDecodeFilebeat(dxEnvelopeAt(t, pair[0], 1, "/f"))
	p1, _ := tryDecodeFilebeat(dxEnvelopeAt(t, pair[1], 1, "/f"))
	if idOf(t, p0) == idOf(t, p1) {
		t.Error("same-TIMESTAMP rows collapsed")
	}
	// strictness: not an export row
	for _, bad := range []string{`{"TIMESTAMP":"2026-11-27 12:08:37.1670340","EVENT_ACTION":"CONNECT"}`, strings.Replace(exp[0], `"QS_ROW_ORDINAL":`, `"X":`, 1),
		strings.Replace(exp[0], `"EVENT_STATUS":"SUCCESSFUL"`, `"EVENT_STATUS":"MAYBE"`, 1)} {
		if _, ok := parseHanaExportRow(bad, "h"); ok {
			t.Errorf("accepted: %.100s", bad)
		}
	}
}

// Real SYSTEMDB records (nameserver) carry the database name SYSTEMDB.
func TestHanaRealSystemDB(t *testing.T) {
	for _, l := range dxFile(t, "hana/real-syslog-systemdb.txt") {
		r, ok := hanaSyslogParse(l)
		if !ok || r.DbName != "SYSTEMDB" || r.ServiceName != "nameserver" || r.ServerPort != "39001" {
			t.Errorf("systemdb: %v %+v", ok, r)
		}
	}
}

// The small real samples (one line per kind): every line is recognised and none foreign.
func TestHanaRealSamplesRecognised(t *testing.T) {
	t0 = t
	for _, l := range dxFile(t, "hana/real-syslog-sample.txt") {
		if _, ok := hanaSyslogParse(l); !ok {
			t.Errorf("syslog sample: %.160s", l)
		}
	}
	for _, l := range dxFile(t, "hana/real-csv-sample.txt") {
		if _, ok := hanaCSVParse(l); !ok {
			t.Errorf("csv sample: %.160s", l)
		}
		if _, k := parseSelfManagedHanaLine(l, hanaTransportLoc("+03:00")); k != pgServerEvent {
			t.Errorf("csv sample (direct): %.160s", l)
		}
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TEST DATA NOTICE: audit_new.log / audit_quoted.log / audit_truncated.log / audit_unquoted_semicolon.log under testdata/hana/ are SYNTHETIC: written
// by hand from SAP's documented "Audit Trail Layout for Trail Target CSV and SYSLOG" (field order, which the real syslog trail follows for fields
// 1-38). They exercise quoting/truncation/zone-less time and are NOT evidence about a real HANA. The REAL HANA 2.00.088 captures are the
// testdata/hana/real-*.{txt,gz} files and are tested in hanareal_test.go (syslog 55 fields, CSV 54 fields, SYS.AUDIT_LOG export rows).

func hanaLines(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile("testdata/hana/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func hanaInfo(t *testing.T, r RawLog) map[string]string {
	m := map[string]string{}
	if r.AdditionalInfo != "" {
		if err := json.Unmarshal([]byte(r.AdditionalInfo), &m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestHanaNewLayoutKinds(t *testing.T) {
	ls := hanaLines(t, "audit_new.log")
	counts := map[string]int{}
	var ev []RawLog
	for _, l := range ls {
		r, k := parseSelfManagedHanaLine(l, nil)
		if k != pgServerEvent {
			t.Fatalf("not recognised: %s", l)
		}
		counts[r.RequestType+"/"+r.Succeeded]++
		ev = append(ev, r)
	}
	want := map[string]int{"SESSION_CONNECT/TRUE": 1, "SESSION_CONNECT/FALSE": 2, "SESSION_DISCONNECT/": 1, "DB_SQL/TRUE": 13, "DB_SQL/FALSE": 1}
	for k, v := range want {
		if counts[k] != v {
			t.Errorf("%s = %d want %d (%v)", k, counts[k], v, counts)
		}
	}
	// connect
	c := ev[0]
	if c.Verb != "CONNECT" || c.QueryCategory != "AUTH" || c.DbUser != "APPUSER" || c.ClientIp != "192.0.2.50" || c.ClientPort != "51022" || c.ClientHostname != "app1.example.com" ||
		c.ServerHostname != "hana1.example.com" || c.DbName != "HXE" || c.SessionId != "400123" || c.ServerType != "HANA" || c.Vendor != "SAP" || c.Product != "SAP HANA" ||
		c.SqlTimestamp != "2026-11-26 10:15:30.123" || c.ServiceName != "indexserver" || c.ServerPort != "39003" || !c.IsParsed {
		t.Errorf("connect: %+v", c)
	}
	// failed login (CONNECT and VALIDATE USER)
	for _, i := range []int{1, 2} {
		f := ev[i]
		if f.RequestType != "SESSION_CONNECT" || f.Succeeded != "FALSE" || f.Verb != "FAILED_CONNECT" || f.DbUser != "MALLORY" || f.QueryCategory != "AUTH" || f.Error == "" {
			t.Errorf("failed login %d: %+v", i, f)
		}
	}
	if hanaInfo(t, ev[1])["hana_audit_level"] != "CRITICAL" || !strings.Contains(ev[1].Error, "authentication failed") {
		t.Errorf("failed login info: %+v", ev[1])
	}
	if ev[3].RequestType != "SESSION_DISCONNECT" {
		t.Errorf("disconnect: %+v", ev[3])
	}
	// select with Turkish text, object, no audit category forced (derived downstream)
	s := ev[4]
	if s.RequestType != "DB_SQL" || s.Verb != "SELECT" || s.Objects != "SALES.CUSTOMERS" || !strings.Contains(s.SqlQuery, "İstanbul") || s.QueryCategory != "" {
		t.Errorf("select: %+v", s)
	}
	if cat, _, _, _ := ParseQuery(s.SqlQuery, s.ServerType); cat != "DQL_SELECT" {
		t.Errorf("select category %q", cat)
	}
	if ev[5].Verb != "INSERT" || !strings.Contains(ev[5].SqlQuery, "O''Brien") || ev[6].Verb != "UPDATE" || ev[6].SqlQuery != `UPDATE SALES.ORDERS SET NOTE = "x" WHERE ID = 1` {
		t.Errorf("dml: %+v %+v", ev[5], ev[6])
	}
	if d := ev[7]; d.Succeeded != "FALSE" || d.Verb != "DELETE" || !strings.Contains(d.Error, "insufficient privilege") {
		t.Errorf("failed delete: %+v", d)
	}
	if ev[9].QueryCategory != "DDL" || ev[10].QueryCategory != "DDL" || ev[9].Objects != "SALES.T1" {
		t.Errorf("ddl: %+v", ev[9])
	}
	for _, i := range []int{11, 12, 13, 14} {
		if ev[i].QueryCategory != "DCL" || ev[i].DbUser != "SYSTEM" {
			t.Errorf("dcl %d: %+v", i, ev[i])
		}
	}
	g := hanaInfo(t, ev[12])
	if g["hana_privilege"] != "SELECT" || g["hana_target_user"] != "NEWUSER" || g["hana_grantable"] != "FALSE" || ev[12].Objects != "SALES.CUSTOMERS" {
		t.Errorf("grant info: %v", g)
	}
	if hanaInfo(t, ev[13])["hana_role"] != "MONITORING" {
		t.Errorf("grant role: %+v", ev[13])
	}
	cfg := ev[15]
	ci := hanaInfo(t, cfg)
	if cfg.QueryCategory != "ADMIN" || cfg.ObjectType != "PARAMETER" || cfg.Objects != "auditing configuration.global_auditing_state" || ci["hana_old_value"] != "true" || ci["hana_new_value"] != "false" {
		t.Errorf("config: %+v", cfg)
	}
	if ev[16].QueryCategory != "ADMIN" || ev[16].SqlQuery != "ALTER AUDIT POLICY qs_data DISABLE" {
		t.Errorf("audit policy: %+v", ev[16])
	}
	x := ev[17]
	xi := hanaInfo(t, x)
	if x.AppUserName != "ALICE" || x.DbName != "HXE" || xi["hana_origin_database"] != "TENANT1" || xi["hana_origin_user"] != "TU1" || xi["hana_xs_user"] != "XSU" || xi["hana_statement_user"] != "STU" || x.SourceProgram != "hdbsql" {
		t.Errorf("extended fields: %+v %v", x, xi)
	}
}

func TestHanaQuotedStatement(t *testing.T) {
	r, k := parseSelfManagedHanaLine(hanaLines(t, "audit_quoted.log")[0], nil)
	if k != pgServerEvent || r.SqlQuery != `SELECT a; b FROM T WHERE c = "x;y" AND d = 'ç;ö'` || r.SessionId != "400123" {
		t.Errorf("%v %+v", k, r)
	}
}

// An unquoted ';' inside the statement shifts the fields. 2.0.116: fixed fields before the statement are read from the left, the fixed tail from the right,
// the middle is the statement; only when the field count exceeds the layout and every fixed field validates.
func TestHanaUnquotedSemicolonParsedFromBothEnds(t *testing.T) {
	base := hanaLines(t, "audit_unquoted_semicolon.log")[0]
	for name, c := range map[string]struct{ stmt, want string }{
		"one semicolon in a literal": {`INSERT INTO S.T VALUES ('a;b')`, `INSERT INTO S.T VALUES ('a;b')`},
		"several semicolons":         {`UPDATE S.T SET a='x;y;z', b='1;2' WHERE id=7;`, `UPDATE S.T SET a='x;y;z', b='1;2' WHERE id=7;`},
		"quoted-looking literal":     {`SELECT "a;b" FROM S.T WHERE c = 'x;y'`, `SELECT "a;b" FROM S.T WHERE c = 'x;y'`},
	} {
		line := strings.Replace(base, `INSERT INTO S.T VALUES ('a;b')`, c.stmt, 1)
		r, k := parseSelfManagedHanaLine(line, nil)
		if k != pgServerEvent || r.SqlQuery != c.want || r.SessionId != "400123" || r.DbUser != "APPUSER" || r.SourceProgram != "hdbsql" {
			t.Errorf("%s: %v query=%q sid=%q user=%q", name, k, r.SqlQuery, r.SessionId, r.DbUser)
		}
	}
}

func TestHanaUnquotedSemicolonNegatives(t *testing.T) {
	base := hanaLines(t, "audit_unquoted_semicolon.log")[0]
	f := strings.Split(base, ";")
	cases := map[string]string{
		"too few fields (one removed after the statement)": strings.Join(append(append([]string{}, f[:30]...), f[31:]...), ";"),
		"bad status":     strings.Replace(base, ";SUCCESSFUL;", ";MAYBE;", 1),
		"bad time":       strings.Replace(base, "2026-11-26 10:15:30.123456", "yesterday", 1),
		"bad level":      strings.Replace(base, ";INFO;", ";LOUD;", 1),
		"non-digit port": strings.Replace(base, ";39003;", ";port;", 1),
		"session id not a number after the statement": strings.Replace(base, ";400123;", ";abc;", 1),
	}
	for name, line := range cases {
		if _, k := parseSelfManagedHanaLine(line, nil); k != pgServerUnknown {
			t.Errorf("%s: must stay unrecognised, got %v", name, k)
		}
	}
}

func TestHanaTruncated(t *testing.T) {
	r, k := parseSelfManagedHanaLine(hanaLines(t, "audit_truncated.log")[0], nil)
	if k != pgServerEvent || hanaInfo(t, r)["qs_statement_truncated"] != "true" || r.SqlQuery != "SELECT * FROM BIG_TABLE WHERE" {
		t.Errorf("%v %+v", k, r)
	}
	// open quote in the statement
	l := strings.Replace(hanaLines(t, "audit_new.log")[4], `;SELECT * FROM SALES.CUSTOMERS WHERE CITY = 'İstanbul';`, `;"SELECT * FROM SALES.CUS`, 1)
	r, k = parseSelfManagedHanaLine(l, nil)
	if k != pgServerEvent || hanaInfo(t, r)["qs_statement_truncated"] != "true" {
		t.Errorf("open quote: %v %+v", k, r)
	}
}

func TestHanaMultilineEscapedBySyslog(t *testing.T) {
	l := strings.Replace(hanaLines(t, "audit_new.log")[4], "SELECT * FROM SALES.CUSTOMERS WHERE", "SELECT *#012FROM SALES.CUSTOMERS#012WHERE", 1)
	payload := "<134>Nov 26 10:15:30 hana1 HDB_HXE: " + l
	r, k := parseHanaSyslog(payload, "192.0.2.9")
	if k != pgServerEvent || !strings.Contains(r.SqlQuery, "SELECT *\nFROM SALES.CUSTOMERS\nWHERE") {
		t.Errorf("%v %+v", k, r.SqlQuery)
	}
}

func TestHanaSyslogHeadersAndTime(t *testing.T) {
	l := hanaLines(t, "audit_new.log")[0]
	// RFC 3164: no zone anywhere -> UTC, host from the record, source from the peer
	r, k := parseHanaSyslog("<134>Nov 26 10:15:30 hana1 hdbaudit: "+l, "192.0.2.9")
	if k != pgServerEvent || r.SqlTimestamp != "2026-11-26 10:15:30.123" || r.LogSource != "syslog:192.0.2.9" || r.ServerHostname != "hana1.example.com" || r.RawPayload == "" {
		t.Errorf("3164: %v %+v", k, r)
	}
	// RFC 5424 with +03:00 header offset, zone-less record -> shifted by the offset
	r, k = parseHanaSyslog("<134>1 2026-11-26T13:15:31+03:00 hana1 HDB_HXE 1234 - - "+l, "")
	if k != pgServerEvent || r.SqlTimestamp != "2026-11-26 07:15:30.123" || r.LogSource != "syslog" {
		t.Errorf("5424 +03: %v %+v", k, r)
	}
	// RFC 5424 with Z -> UTC
	r, _ = parseHanaSyslog("<134>1 2026-11-26T10:15:31Z hana1 HDB_HXE 1234 - - "+l, "")
	if r.SqlTimestamp != "2026-11-26 10:15:30.123" {
		t.Errorf("5424 Z: %+v", r.SqlTimestamp)
	}
	// zone inside the record wins; event time is never the forwarding time
	l2 := strings.Replace(l, "2026-11-26 10:15:30.123456", "2026-11-26T10:15:30.123456+02:00", 1)
	r, _ = parseHanaSyslog("<134>1 2026-12-31T23:59:59Z hana1 HDB_HXE 1234 - - "+l2, "")
	if r.SqlTimestamp != "2026-11-26 08:15:30.123" {
		t.Errorf("record zone: %+v", r.SqlTimestamp)
	}
	// unheaded raw line
	if _, k := parseHanaSyslog(l, "192.0.2.9"); k != pgServerEvent {
		t.Error("raw line")
	}
	// Filebeat: event.timezone
	r, k = parseSelfManagedHanaLine(l, hanaLoc("+03:00"))
	if k != pgServerEvent || r.SqlTimestamp != "2026-11-26 07:15:30.123" {
		t.Errorf("filebeat tz: %+v", r.SqlTimestamp)
	}
	if hanaLoc("Europe/Istanbul") == nil || hanaLoc("") != nil {
		t.Error("hanaLoc")
	}
}

func TestHanaFilebeatPath(t *testing.T) {
	l := hanaLines(t, "audit_new.log")[1]
	msg, _ := json.Marshal(l)
	env := `{"@metadata":{"beat":"filebeat"},"agent":{"type":"filebeat","name":"fb1"},"host":{"name":"hana-fb.example.com"},"event":{"timezone":"+03:00"},"message":` + string(msg) + `}`
	r, ok := tryDecodeFilebeat([]byte(env))
	if !ok || !r.IsParsed || r.RequestType != "SESSION_CONNECT" || r.Succeeded != "FALSE" || r.LogSource != "filebeat:hana-fb.example.com" || r.SqlTimestamp != "2026-11-26 07:15:31.000" || r.Signature == "" {
		t.Errorf("%v %+v", ok, r)
	}
}

func TestHanaNegatives(t *testing.T) {
	pg := "2026-11-26 10:15:30.123 UTC [1234] app@db LOG:  connection authorized: user=app database=db"
	semi := strings.Repeat("2026-11-26 10:15:30;", 1) + strings.Repeat("a;", 30) + "b"
	cases := []string{
		pg,
		`{"atype":"authenticate","ts":{"$date":"2026-11-26T10:15:30.123+00:00"}}`,
		`{"real_userid":{"domain":"local","user":"x"},"timestamp":"2026-11-26T10:15:30.123Z"}`,
		`LEEF:2.0|IBM|Guardium|11|Login|devTime=Nov 26 2026 10:15:30	usrName=x`,
		`{"class":"GDM_CONSTRUCT_TEXT","sql":"select 1"}`,
		`2026-11-26T10:15:30.123456Z,hana1,db1,1,2,3,SELECT,x`,
		`2026-11-26 10:15:30,12,"root","db1",QUERY,"select 1",0`,
		"<134>Nov 26 10:15:30 host sshd[22]: Accepted publickey for root from 192.0.2.1",
		"<134>Nov 26 10:15:30 host app: " + semi,
		semi,
		"",
		"just text",
	}
	for _, c := range cases {
		if _, k := parseSelfManagedHanaLine(c, nil); k != pgServerUnknown {
			t.Errorf("line recognised as HANA: %q", c)
		}
		if _, k := parseHanaSyslog(c, "192.0.2.9"); k != pgServerUnknown {
			t.Errorf("syslog recognised as HANA: %q", c)
		}
	}
	good := hanaLines(t, "audit_new.log")[0]
	bad := []string{
		strings.Replace(good, ";SUCCESSFUL;", ";MAYBE;", 1),
		strings.Replace(good, ";INFO;", ";LOUD;", 1),
		strings.Replace(good, "2026-11-26 10:15:30.123456", "26.11.2026 10:15", 1),
		strings.Replace(good, "2026-11-26 10:15:30.123456", "2026-11-26 10:15:30 CEST", 1),
		strings.Replace(good, ";90;39003;", ";xx;39003;", 1),
		strings.Replace(good, ";400123;", ";4x;", 1),
	}
	for _, c := range bad {
		if _, k := parseSelfManagedHanaLine(c, nil); k != pgServerUnknown {
			t.Errorf("malformed line accepted: %q", c)
		}
	}
	// the real record has 55 fields: trailing fields are ignored, not rejected by count
	if _, k := parseSelfManagedHanaLine(good+strings.Repeat(";", 4), nil); k != pgServerEvent {
		t.Error("trailing empty fields must be accepted")
	}
}

func TestHanaLongStatement(t *testing.T) {
	l := strings.Replace(hanaLines(t, "audit_new.log")[4], "SELECT * FROM SALES.CUSTOMERS WHERE CITY = 'İstanbul'", "SELECT "+strings.Repeat("c1, ", 5000)+"c2 FROM SALES.CUSTOMERS", 1)
	r, k := parseSelfManagedHanaLine(l, nil)
	if k != pgServerEvent || len(r.SqlQuery) < 20000 || r.SessionId != "400123" {
		t.Errorf("%v %d", k, len(r.SqlQuery))
	}
}

// E8 (lab E2E): rsyslog's %msg% of a message from the local socket starts with a space, so the documented plain block (RFC 5424 template, no
// trimming) delivered "... hdbindexserver - -  2026-11-26 23:08:12..." (two spaces). The product trims it; every line must be an event.
func TestHanaSyslogLeadingSpace(t *testing.T) {
	for _, l := range hanaLines(t, "audit_new.log") {
		want, wk := parseHanaSyslog("<13>1 2026-11-26T23:08:12.7+03:00 hana1 hdbindexserver - - "+l, "")
		if wk != pgServerEvent {
			continue
		}
		for _, form := range []string{
			"<13>1 2026-11-26T23:08:12.7+03:00 hana1 hdbindexserver - -  " + l,                // 5424, rsyslog %msg% with its leading space
			"<13>1 2026-11-26T23:08:12.7+03:00 hana1 hdbindexserver - -   " + l,               // 5424, two leading spaces
			"<13>Nov 26 23:08:12 hana1 hdbindexserver:  " + l,                                 // 3164 body with an extra space
			"<13>Nov 26 23:08:12 hana1 hdbindexserver[4711]:  " + l,                           // 3164 with pid
			"<13>1 2026-11-26T23:08:12+03:00 hana1 hdbindexserver 4711 - [x@1 a=\"b\"]  " + l, // structured data
		} {
			r, k := parseHanaSyslog(form, "192.0.2.9")
			if k != pgServerEvent || r.SqlQuery != want.SqlQuery || r.DbUser != want.DbUser {
				t.Errorf("not recognised with a leading space: %q (%v)", form[:60], k)
			}
		}
	}
	if _, k := parseHanaSyslog("<13>1 2026-11-26T23:08:12.7+03:00 hana1 hdbindexserver - -  hello world", ""); k == pgServerEvent {
		t.Error("junk must stay unrecognised")
	}
}

// Lab test 2.0.116: a real 55-field syslog record (26 fixed fields after the statement, last ones empty) with unquoted ';' in the statement matched BOTH the
// 22- and the 26-field tail and was refused. The combination with a numeric session id right after the statement wins; other negatives stay refused.
func TestHanaUnquotedSemicolonOnRealFiftyFiveFieldRecord(t *testing.T) {
	var base string
	for _, l := range hanaLines(t, "real-syslog-sample.txt") {
		if strings.Contains(l, "INSERT INTO QS_TEST.T1 VALUES (1, 'row 1')") && strings.Count(l, ";") == 54 {
			base = l
			break
		}
	}
	if base == "" {
		t.Fatal("no 55-field INSERT line in the sample")
	}
	for name, stmt := range map[string]string{
		"one semicolon":      `INSERT INTO QS_TEST.T1 VALUES (1, 'a;b')`,
		"two semicolons":     `INSERT INTO QS_TEST.T1 VALUES (1, 'a;b;c')`,
		"several semicolons": `UPDATE QS_TEST.T1 SET TXT='x;y;z', n='1;2' WHERE ID=7;`,
	} {
		line := strings.Replace(base, `INSERT INTO QS_TEST.T1 VALUES (1, 'row 1')`, stmt, 1)
		r, k := parseHanaSyslog(line, "192.0.2.9")
		if k != pgServerEvent || r.SqlQuery != stmt || r.SessionId != "203191" || r.DbUser != "QS_APP" || r.SourceProgram != "python3" {
			t.Errorf("%s: %v query=%q sid=%q user=%q", name, k, r.SqlQuery, r.SessionId, r.DbUser)
		}
	}
	// still refused: a fixed field that does not validate
	bad := strings.Replace(strings.Replace(base, `INSERT INTO QS_TEST.T1 VALUES (1, 'row 1')`, `INSERT INTO QS_TEST.T1 VALUES (1, 'a;b')`, 1), ";SUCCESSFUL;", ";MAYBE;", 1)
	if _, k := parseHanaSyslog(bad, "192.0.2.9"); k != pgServerUnknown {
		t.Errorf("bad status must stay unrecognised, got %v", k)
	}
}

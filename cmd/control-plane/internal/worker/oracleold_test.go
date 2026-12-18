// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"os"
	"strings"
	"testing"
)

// Real syslog lines of Oracle XE 11g / 18c / 21c (2.0.115 lab, scrubbed): testdata/oracle/ora-11g-18c-syslog-samples.txt and xe21-syslog-samples.txt.
// Sections start with a "---<label>" line.
func oracleSections(t *testing.T, file string) map[string][]string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(l, "---"):
			cur = strings.TrimPrefix(l, "---")
		case strings.TrimSpace(l) != "" && cur != "":
			out[cur] = append(out[cur], l)
		}
	}
	return out
}

func parseAll(t *testing.T, lines []string) []RawLog {
	t.Helper()
	oracleReset(t)
	var out []RawLog
	for _, l := range lines {
		raw, kind := parseOracleSyslog(l, "10.9.9.9")
		if kind != oracleEvent {
			t.Fatalf("not parsed (kind %v): %.160s", kind, l)
		}
		out = append(out, raw)
	}
	return out
}

func TestOracleSysdbaSyslogExtraFields18cAnd21c(t *testing.T) {
	s := oracleSections(t, "testdata/oracle/xe21-syslog-samples.txt")
	evs := parseAll(t, s["TRAD-SYS"])
	if len(evs) != 4 {
		t.Fatalf("%d", len(evs))
	}
	// STARTUP: the SYSDBA placeholder session and the empty client address are not stored; the instance host is the syslog host
	st := evs[0]
	if st.Verb != "STARTUP" || st.ServerHostname != "db1.example.com" || st.SessionId != "" || st.ClientIp != "" || st.ClientHostname != "db1.example.com" || st.OsUser != "oracle" ||
		!strings.Contains(st.AdditionalInfo, `"action":"138"`) || st.SqlTimestamp != "2026-11-27 07:29:29.012" {
		t.Fatalf("startup: %+v", st)
	}
	c := evs[1]
	if c.RequestType != "SESSION_CONNECT" || c.QueryCategory != "AUTH" || c.Succeeded != "TRUE" || c.DbUser != "/" || c.ClientWrkstn != "pts/0" || c.SessionId != "" ||
		!strings.Contains(c.AdditionalInfo, `"privilege":"SYSDBA"`) || !strings.Contains(c.AdditionalInfo, `"action":"100"`) {
		t.Fatalf("connect: %+v", c)
	}
	if evs[2].DbUser != "/" || !strings.Contains(evs[2].AdditionalInfo, `"dbid":"2222222222"`) {
		t.Fatalf("dbid: %+v", evs[2])
	}
	// the same lines as RFC 3164
	for _, e := range parseAll(t, s["3164"]) {
		if e.Verb != "STARTUP" && e.RequestType != "SESSION_CONNECT" || e.ServerHostname != "db1.example.com" {
			t.Fatalf("3164: %+v", e)
		}
	}
	// 18c
	s18 := oracleSections(t, "testdata/oracle/ora-11g-18c-syslog-samples.txt")
	e18 := parseAll(t, s18["18c trad SYS"])
	if len(e18) != 2 || e18[0].Verb != "STARTUP" || e18[1].RequestType != "SESSION_CONNECT" {
		t.Fatalf("18c: %+v", e18)
	}
	// 11g (short layout ending at DBID) keeps working
	e11 := parseAll(t, s18["11g TRAD SYS (audit_trail=DB, audit_syslog_level)"])
	if len(e11) != 3 || e11[0].Verb != "STARTUP" || e11[1].RequestType != "SESSION_CONNECT" || !strings.Contains(e11[2].AdditionalInfo, `"dbid":"2222222222"`) {
		t.Fatalf("11g: %+v", e11)
	}
	// unified 18c without PDB_GUID
	u := parseAll(t, s18["18c unified (no PDB_GUID)"])
	if len(u) != 3 || u[0].RequestType != "SESSION_CONNECT" || u[1].Verb != "INSERT" || u[1].Objects != "APP.ORDERS" || u[1].DbUser != "APP" {
		t.Fatalf("18c unified: %+v", u)
	}
}

func TestOracleOSAuditSyslogFormat(t *testing.T) {
	// audit_trail=OS, statement audit: numeric ACTION, no SQL text
	s := oracleSections(t, "testdata/oracle/ora-11g-18c-syslog-samples.txt")
	evs := parseAll(t, s["11g audit_trail=OS (statement audit to syslog, numeric ACTION, no SQL text)"])
	if len(evs) != 4 {
		t.Fatalf("%d", len(evs))
	}
	lg := evs[0]
	if lg.RequestType != "SESSION_CONNECT" || lg.Succeeded != "TRUE" || lg.DbUser != "APP" || lg.OsUser != "oracle" || lg.ClientIp != "127.0.0.1" || lg.ClientPort != "40614" ||
		lg.SessionId != "100022" || lg.ClientHostname != "db1.example.com" || lg.ServerHostname != "db1.example.com" || lg.LogSource != "syslog:10.9.9.9" ||
		strings.Contains(lg.AdditionalInfo, "qs_no_sql_text") || !strings.Contains(lg.AdditionalInfo, `"audit_trail":"os"`) {
		t.Fatalf("logon: %+v", lg)
	}
	sel := evs[1]
	if sel.RequestType != "DB_SQL" || sel.Verb != "SELECT" || sel.QueryCategory != "DQL_SELECT" || sel.Objects != "SYS.DUAL" || sel.SqlQuery != "" ||
		!strings.Contains(sel.AdditionalInfo, `"qs_no_sql_text":"true"`) || sel.Succeeded != "TRUE" {
		t.Fatalf("select: %+v", sel)
	}
	ins := evs[3]
	if ins.Verb != "INSERT" || ins.Objects != "APP.ORDERS" || ins.DbUser != "APP" || !strings.Contains(ins.AdditionalInfo, `"statement_id":"1403"`) {
		t.Fatalf("insert: %+v", ins)
	}
	// XE 21 flavour (TERMINAL, COMMENT$TEXT with embedded double quotes, CURRENT_USER, PRIV$USED): one success, three failed logons ORA-01017
	x := parseAll(t, oracleSections(t, "testdata/oracle/xe21-syslog-samples.txt")["TRAD-OS"])
	if len(x) != 4 || x[0].Succeeded != "TRUE" || x[0].ClientWrkstn != "pts/0" || x[0].CurrentDbUser != "APP" || x[0].ClientIp != "127.0.0.1" {
		t.Fatalf("xe21 os: %+v", x)
	}
	for _, f := range x[1:] {
		if f.RequestType != "SESSION_CONNECT" || f.Succeeded != "FALSE" || !strings.HasPrefix(f.Error, "ORA-01017") || f.QueryCategory != "AUTH" || f.DbUser != "APP" {
			t.Fatalf("failed logon: %+v", f)
		}
	}
	// distinct records are distinct events
	seen := map[string]bool{}
	for _, e := range append(evs, x...) {
		if seen[e.Signature] {
			t.Fatal("duplicate signature")
		}
		seen[e.Signature] = true
	}
}

func TestOracleUnknownVariantsStayUnrecognised(t *testing.T) {
	oracleReset(t)
	osLine := `<134>1 2026-11-27T07:49:09.793062+00:00 db1.example.com Oracle - - -  Audit[413]: LENGTH: "228" SESSIONID:[6] "100022" ENTRYID:[1] "2" STATEMENT:[1] "3" USERID:[3] "APP" USERHOST:[15] "db1.example.com" ACTION:[1] "3" RETURNCODE:[1] "0" OBJ$CREATOR:[3] "SYS" OBJ$NAME:[4] "DUAL" OS$USERID:[6] "oracle" DBID:[10] "2222222222" `
	if _, k := parseOracleSyslog(osLine, ""); k != oracleEvent {
		t.Fatal("baseline line must parse")
	}
	trad := `<134>1 2026-11-27T07:29:29.067620+00:00 db1.example.com Oracle - - -  Audit[567]: LENGTH : '252' ACTION :[7] 'CONNECT' DATABASE USER:[1] '/' PRIVILEGE :[6] 'SYSDBA' CLIENT USER:[6] 'oracle' CLIENT TERMINAL:[5] 'pts/0' STATUS:[1] '0' DBID:[0] '' SESSIONID:[10] '4294967295' USERHOST:[15] 'db1.example.com' CLIENT ADDRESS:[0] '' ACTION NUMBER:[3] '100' `
	if _, k := parseOracleSyslog(trad, ""); k != oracleEvent {
		t.Fatal("baseline line must parse")
	}
	bad := map[string]string{
		"unknown key (OS)":          strings.Replace(osLine, `OS$USERID:[6]`, `SQL$TEXT:[6]`, 1),
		"truncated value (OS)":      strings.Replace(osLine, `"2222222222" `, `"22222`, 1),
		"declared length wrong":     strings.Replace(osLine, `OBJ$NAME:[4] "DUAL"`, `OBJ$NAME:[9] "DUAL"`, 1),
		"no action (OS)":            strings.Replace(osLine, ` ACTION:[1] "3"`, ``, 1),
		"non numeric action (OS)":   strings.Replace(osLine, `ACTION:[1] "3"`, `ACTION:[1] "x"`, 1),
		"duplicate key (OS)":        osLine + `SESSIONID:[1] "1"`,
		"single quotes (OS form)":   strings.Replace(osLine, `"2222222222"`, `'2222222222'`, 1),
		"incomplete extra group":    strings.Replace(trad, ` CLIENT ADDRESS:[0] ''`, ``, 1),
		"extra group out of order":  strings.Replace(trad, `SESSIONID:[10] '4294967295' USERHOST:[15] 'db1.example.com'`, `USERHOST:[15] 'db1.example.com' SESSIONID:[10] '4294967295'`, 1),
		"unknown trailing field":    trad + `FOO:[1] 'x'`,
		"missing ACTION NUMBER":     strings.Replace(trad, ` ACTION NUMBER:[3] '100'`, ``, 1),
		"truncated traditional":     trad[:len(trad)-20],
		"postgres line":             `<134>1 2026-11-27T07:29:29+00:00 db1 postgres 1 - - 2026-11-27 07:29:29 UTC:127.0.0.1(1):u@d:[1]:LOG:  connection authorized`,
		"mysql audit line":          `<134>1 2026-11-27T07:29:29+00:00 db1 mysql_audit 1 - - {"timestamp":"2026-11-27 07:29:29","id":0,"class":"general"}`,
		"unified without Oracle id": strings.Replace(osLine, `Audit[413]: LENGTH: "228"`, `Aud[413]: LENGTH: "228"`, 1),
	}
	for name, l := range bad {
		if _, k := parseOracleSyslog(l, ""); k != oracleUnknown {
			t.Errorf("%s: recognised (kind %v)", name, k)
		}
	}
}

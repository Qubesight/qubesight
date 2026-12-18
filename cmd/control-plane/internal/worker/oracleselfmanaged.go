// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Oracle Database running on its own server (self-managed): unified audit. Three transports are supported:
//  1. Syslog (UNIFIED_AUDIT_SYSTEMLOG, 18c+; verified on a real Oracle AI Database 26ai Free): one short record per audit row
//     ("Oracle Unified Audit[pid]: LENGTH: 'n' TYPE:"4" DBID:"..." SESID:"..." ... ACTION:"100" RETCODE:"1017" SCHEMA:"..." OBJNAME:"..." PDB_GUID:"..."" ). The record has NO SQL
//     text, client address or event time: the time is the time in the syslog header (the moment the database server's syslog service wrote the record; in RFC 5424
//     the UTC offset is in the header, in RFC 3164 there is no zone or year -> UTC is assumed).
//  2. Traditional AUDIT_SYSLOG_LEVEL line ("Oracle Audit[pid]: LENGTH : 'n' ACTION :[n] '...' DATABASE USER:[n] '...' ..."): implemented from the format in the Oracle documentation,
//     not run on a real server.
//  3. Export job (tools/audit-export/oracle): UNIFIED_AUDIT_TRAIL rows as JSON lines (keys are column names), carried by Filebeat. The most complete
//     path (SQL text, bind values, client address in "(HOST=...)" inside AUTHENTICATION_TYPE).
// The event is Oracle (ServerType ORACLE, vendor Oracle): it is not AWS RDS; awsRDSNative/azureNative are off (the cloud built-in ignore rules do not apply).

var oracleActionNames = map[int]string{}

func init() {
	for _, kv := range strings.Split(oracleActionTable, "\n") {
		if i := strings.IndexByte(kv, '='); i > 0 {
			if n, err := strconv.Atoi(kv[:i]); err == nil {
				oracleActionNames[n] = kv[i+1:]
			}
		}
	}
}

// oracleVerb: converts the audit action name to an operation verb (the unified audit table says "GRANT", "EXECUTE"; AUDIT_ACTIONS says "GRANT OBJECT", "PL/SQL EXECUTE").
func oracleVerb(name string) string {
	n := strings.ToUpper(strings.TrimSpace(name))
	switch n {
	case "GRANT OBJECT", "GRANT ROLE", "GRANT SYSTEM PRIVILEGE", "GRANT PRIVILEGE":
		return "GRANT"
	case "REVOKE OBJECT", "REVOKE ROLE", "REVOKE SYSTEM PRIVILEGE", "REVOKE PRIVILEGE":
		return "REVOKE"
	case "PL/SQL EXECUTE", "EXECUTE PROCEDURE":
		return "EXECUTE"
	case "AUDIT OBJECT":
		return "AUDIT"
	case "NOAUDIT OBJECT":
		return "NOAUDIT"
	}
	return n
}

const oracleDropImplicit = "oracle_implicit_row"

// oracleKind: the outcome of a row.
type oracleKind int

const (
	oracleUnknown oracleKind = iota
	oracleEvent
	oracleSkip // the implicit second row of the same statement: not written, counted
)

var oracleSysIndex = regexp.MustCompile(`^SYS_C\d+$`)

// oracleErrorText: the Oracle message for common return codes (otherwise only ORA-nnnnn).
var oracleErrorTexts = map[int]string{
	1017:  "invalid credential or not authorized; logon denied",
	28000: "the account is locked; login denied",
	28001: "the password has expired",
	1045:  "user lacks CREATE SESSION privilege; logon denied",
	28009: "connection as SYS should be as SYSDBA or SYSOPER",
	1031:  "insufficient privileges",
	2004:  "security violation",
	942:   "table or view does not exist",
	1918:  "user does not exist",
}

func oracleError(code int) string {
	if t, ok := oracleErrorTexts[code]; ok {
		return fmt.Sprintf("ORA-%05d: %s", code, t)
	}
	return fmt.Sprintf("ORA-%05d", code)
}

// oracleIsAuth: login/logout actions.
func oracleAuthKind(verb string) string {
	switch verb {
	case "LOGON", "CONNECT":
		return "SESSION_CONNECT"
	case "LOGOFF", "LOGOFF BY CLEANUP", "DISCONNECT":
		return "SESSION_DISCONNECT"
	}
	return ""
}

// oracleFill: common final mapping. verb is the normalised action; ret = RETURN_CODE.
func oracleFill(raw *RawLog, verb string, ret int, hasSQL bool) {
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "ORACLE", "Oracle", "Oracle Database", "oracle"
	raw.Verb, raw.RuleDescription = verb, verb
	raw.awsRDSNative, raw.azureNative = false, false
	if rt := oracleAuthKind(verb); rt != "" {
		raw.RequestType, raw.QueryCategory = rt, "AUTH"
		raw.SqlQuery = ""
		if rt == "SESSION_DISCONNECT" {
			raw.SessionEnd = raw.SqlTimestamp
			raw.Verb = "DISCONNECT"
			raw.Succeeded = ""
			return
		}
		raw.Verb = "LOGON"
	} else {
		raw.RequestType = "DB_SQL"
		if !hasSQL {
			// There is no SQL in the syslog record: the type comes from the action name (CREATE TABLE -> DDL, SELECT -> DQL_SELECT...).
			if c, _, _, _ := ParseQuery(verb+" ", "ORACLE"); c != "" && c != "UNKNOWN" {
				raw.QueryCategory = c
			}
		}
	}
	if ret != 0 {
		raw.Succeeded, raw.Error = "FALSE", oracleError(ret)
	} else {
		raw.Succeeded = "TRUE"
	}
}

// ---------------------------------------------------------------------------------------------------------------------------
// Export job (Filebeat JSON)

func looksLikeOracleExport(sniff map[string]json.RawMessage) bool {
	has := func(k string) bool { _, ok := sniff[k]; return ok }
	for _, k := range []string{"atype", "real_userid", "category", "action_id"} {
		if has(k) {
			return false
		}
	}
	// unified audit trail (UNIFIED_AUDIT_TRAIL columns)
	uni := true
	for _, k := range []string{"EVENT_TIMESTAMP_UTC", "ACTION_NAME", "SESSIONID", "ENTRY_ID", "DBUSERNAME"} {
		if !has(k) {
			uni = false
		}
	}
	if uni {
		return true
	}
	// traditional audit trail (DBA_AUDIT_TRAIL columns; the time is the UTC rendering of EXTENDED_TIMESTAMP)
	for _, k := range []string{"EXTENDED_TIMESTAMP_UTC", "ACTION_NAME", "SESSIONID", "ENTRYID", "USERNAME"} {
		if !has(k) {
			return false
		}
	}
	return !has("DBUSERNAME")
}

var (
	oracleClientHost = regexp.MustCompile(`(?i)\(HOST=([^)]*)\)`)
	oracleClientPort = regexp.MustCompile(`(?i)\(PORT=(\d+)\)`)
)

// oracleTrimSQL: strips the NUL bytes (seen in real audit rows) and whitespace at the end of SQL_TEXT.
func oracleTrimSQL(s string) string {
	return strings.TrimRight(s, "\x00 \r\n\t")
}

// oracleExportTime: "2026-11-26T18:49:20.906000" (UTC) -> "2006-01-02 15:04:05.000".
func oracleExportTime(s string) (string, bool) {
	return mssqlEventTime(s)
}

// oracleExportIdentity: the event identity of an export row. It is built from the row's own keys (time, session, entry, statement, DBID, instance) and the database name;
// the name of the machine that RUNS THE JOB does NOT enter the identity: even if two jobs for the same database (e.g. one on each node in RAC) export the same row twice,
// QubeSight stores a single event. If there is no database name (the 18c view) the server label (SERVER_HOST, otherwise the job's machine) is used.
func oracleExportIdentity(parts []string, dbUnique, serverLabel string) string {
	h := sha256.Sum256([]byte(strings.Join(append(parts, firstNonEmpty(dbUnique, serverLabel)), "|")))
	return hex.EncodeToString(h[:])
}

func mapOracleExport(line, host string, raw *RawLog) oracleKind {
	var obj map[string]any
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber() // SESSIONID has 20 digits: converted to float it would lose precision
	if err := dec.Decode(&obj); err != nil {
		return oracleUnknown
	}
	str := func(k string) string { return strings.TrimSpace(looseString(obj[k])) }
	if _, ok := obj["EXTENDED_TIMESTAMP_UTC"]; ok {
		return mapOracleTraditionalExport(obj, line, host, raw)
	}
	// server: SERVER_HOST in the row (the machine of the instance that wrote the event; in RAC not the job machine), otherwise the job's machine
	serverHost := firstNonEmpty(str("SERVER_HOST"), host)
	ts, ok := oracleExportTime(str("EVENT_TIMESTAMP_UTC"))
	if !ok {
		return oracleUnknown
	}
	verb := oracleVerb(str("ACTION_NAME"))
	if verb == "" {
		return oracleUnknown
	}
	sqlText := oracleTrimSQL(looseString(obj["SQL_TEXT"]))
	object := str("OBJECT_NAME")
	// Implicit rows (verified on a real engine): an UPDATE/DELETE/MERGE statement also writes a SELECT row next to the write row (same STATEMENT_ID);
	// CREATE TABLE also writes a CREATE INDEX row for the system index (SYS_Cnnnnnn) of the primary key.
	switch verb {
	case "SELECT":
		if w := sqlFirstWordUpper(sqlText); w == "UPDATE" || w == "DELETE" || w == "MERGE" {
			return oracleSkip
		}
	case "CREATE INDEX":
		if oracleSysIndex.MatchString(object) {
			return oracleSkip
		}
	}
	ret := 0
	if rc := str("RETURN_CODE"); rc != "" {
		ret, _ = strconv.Atoi(rc)
	}
	raw.SqlTimestamp = ts
	raw.ServerHostname = serverHost
	raw.DbUser = str("DBUSERNAME")
	raw.CurrentDbUser = str("CURRENT_USER")
	raw.OsUser = str("OS_USERNAME")
	raw.ClientHostname = str("USERHOST")
	raw.ClientWrkstn = str("TERMINAL")
	raw.SourceProgram = str("CLIENT_PROGRAM_NAME")
	raw.Program = raw.SourceProgram
	raw.SessionId = str("SESSIONID")
	raw.ProcessId = str("OS_PROCESS")
	raw.DbName = str("CON_NAME")
	raw.ServiceName = firstNonEmpty(str("CON_NAME"), str("DB_UNIQUE_NAME"))
	raw.SqlQuery = sqlText
	raw.BindVarVal = oracleTrimSQL(looseString(obj["SQL_BINDS"]))
	raw.ObjectType = ""
	if schema := str("OBJECT_SCHEMA"); object != "" {
		if schema != "" {
			object = schema + "." + object
		}
		raw.Objects = object
	}
	// Client address: AUTHENTICATION_TYPE = "(TYPE=(DATABASE));(CLIENT ADDRESS=((PROTOCOL=tcp)(HOST=10.0.0.5)(PORT=51234)));"
	at := looseString(obj["AUTHENTICATION_TYPE"])
	if m := oracleClientHost.FindStringSubmatch(at); m != nil {
		if isIPLiteral(strings.TrimSpace(m[1])) {
			raw.ClientIp = strings.TrimSpace(m[1])
		} else if raw.ClientHostname == "" {
			raw.ClientHostname = strings.TrimSpace(m[1])
		}
	}
	if m := oracleClientPort.FindStringSubmatch(at); m != nil {
		raw.ClientPort = m[1]
	}
	oracleFill(raw, verb, ret, sqlText != "")
	if raw.RequestType == "DB_SQL" && sqlText == "" {
		// No SQL text (e.g. a GRANT... system privilege row): the type comes from the action
		if c, _, _, _ := ParseQuery(verb+" ", "ORACLE"); c != "" && c != "UNKNOWN" {
			raw.QueryCategory = c
		}
	}
	extra := map[string]string{}
	for _, k := range []string{"UNIFIED_AUDIT_POLICIES", "SYSTEM_PRIVILEGE_USED", "ROLE", "TARGET_USER", "OBJECT_PRIVILEGES", "ADDITIONAL_INFO", "DB_UNIQUE_NAME", "DBID", "INSTANCE_ID", "AUDIT_TYPE", "STATEMENT_ID"} {
		if v := str(k); v != "" {
			extra[strings.ToLower(k)] = v
		}
	}
	if len([]rune(looseString(obj["SQL_TEXT"]))) >= 16000 {
		extra["qs_statement_truncated"] = "true"
	}
	if b, err := json.Marshal(extra); err == nil && len(extra) > 0 {
		raw.AdditionalInfo = string(b)
	}
	raw.Signature = oracleExportIdentity([]string{str("EVENT_TIMESTAMP_UTC"), str("SESSIONID"), str("ENTRY_ID"), str("STATEMENT_ID"), str("DBID"), str("INSTANCE_ID")}, str("DB_UNIQUE_NAME"), serverHost)
	raw.SequenceOrOffset = "ora:" + raw.Signature // the UNIFIED_AUDIT_TRAIL row's own keys (time, SESSIONID, ENTRY_ID, STATEMENT_ID...)
	raw.RawPayload = line
	return oracleEvent
}

// mapOracleTraditionalExport: the export job's QS_ORA_MODE=traditional output (DBA_AUDIT_TRAIL column names; EXTENDED_TIMESTAMP_UTC = the UTC representation of EXTENDED_TIMESTAMP).
// 11g-19c with audit_trail=DB,EXTENDED. SQL_TEXT arrives with the view's own limit (2000 characters): a statement that reaches the limit is marked.
func mapOracleTraditionalExport(obj map[string]any, line, host string, raw *RawLog) oracleKind {
	str := func(k string) string { return strings.TrimSpace(looseString(obj[k])) }
	serverHost := firstNonEmpty(str("SERVER_HOST"), host)
	ts, ok := oracleExportTime(str("EXTENDED_TIMESTAMP_UTC"))
	if !ok {
		return oracleUnknown
	}
	verb := oracleVerb(str("ACTION_NAME"))
	if verb == "" {
		return oracleUnknown
	}
	sqlText := oracleTrimSQL(looseString(obj["SQL_TEXT"]))
	object := str("OBJ_NAME")
	switch verb {
	case "SELECT":
		if w := sqlFirstWordUpper(sqlText); w == "UPDATE" || w == "DELETE" || w == "MERGE" {
			return oracleSkip
		}
	case "CREATE INDEX":
		if oracleSysIndex.MatchString(object) {
			return oracleSkip
		}
	}
	ret := 0
	if rc := str("RETURNCODE"); rc != "" {
		ret, _ = strconv.Atoi(rc)
	}
	raw.SqlTimestamp = ts
	raw.ServerHostname = serverHost
	raw.DbUser = str("USERNAME")
	raw.OsUser = str("OS_USERNAME")
	raw.ClientHostname = str("USERHOST")
	raw.ClientWrkstn = str("TERMINAL")
	raw.SessionId = str("SESSIONID")
	raw.ProcessId = str("OS_PROCESS")
	raw.DbName = str("CON_NAME")
	raw.ServiceName = firstNonEmpty(str("CON_NAME"), str("DB_UNIQUE_NAME"))
	raw.SqlQuery = sqlText
	raw.BindVarVal = oracleTrimSQL(looseString(obj["SQL_BIND"]))
	if owner := str("OWNER"); object != "" {
		if owner != "" {
			object = owner + "." + object
		}
		raw.Objects = object
	}
	// client address: COMMENT_TEXT = "Authenticated by: DATABASE;... Client address: (ADDRESS=(PROTOCOL=tcp)(HOST=10.0.0.5)(PORT=51234))"
	ct := looseString(obj["COMMENT_TEXT"])
	if m := oracleClientHost.FindStringSubmatch(ct); m != nil {
		if isIPLiteral(strings.TrimSpace(m[1])) {
			raw.ClientIp = strings.TrimSpace(m[1])
		} else if raw.ClientHostname == "" {
			raw.ClientHostname = strings.TrimSpace(m[1])
		}
	}
	if m := oracleClientPort.FindStringSubmatch(ct); m != nil {
		raw.ClientPort = m[1]
	}
	oracleFill(raw, verb, ret, sqlText != "")
	if raw.RequestType == "DB_SQL" && sqlText == "" {
		if c, _, _, _ := ParseQuery(verb+" ", "ORACLE"); c != "" && c != "UNKNOWN" {
			raw.QueryCategory = c
		}
	}
	extra := map[string]string{"audit_trail": "traditional"}
	for _, k := range []string{"PRIV_USED", "SYS_PRIVILEGE", "GRANTEE", "AUDIT_OPTION", "DB_UNIQUE_NAME", "DBID", "INSTANCE_NUMBER", "STATEMENTID"} {
		if v := str(k); v != "" {
			extra[strings.ToLower(k)] = v
		}
	}
	if len([]rune(sqlText)) >= 2000 { // the view's column holds 2000 characters
		extra["qs_statement_truncated"] = "true"
	}
	if b, err := json.Marshal(extra); err == nil {
		raw.AdditionalInfo = string(b)
	}
	raw.Signature = oracleExportIdentity([]string{str("EXTENDED_TIMESTAMP_UTC"), str("SESSIONID"), str("ENTRYID"), str("STATEMENTID"), str("DBID"), str("INSTANCE_NUMBER")}, str("DB_UNIQUE_NAME"), serverHost)
	raw.SequenceOrOffset = "ora:" + raw.Signature
	raw.RawPayload = line
	return oracleEvent
}

// ---------------------------------------------------------------------------------------------------------------------------
// Syslog

var (
	oraRe5424  = regexp.MustCompile(`(?s)^<\d{1,3}>1 (\S+) (\S+) \S+ \S+ \S+ (?:-|(?:\[[^\]]*\])+) ?(.*)$`)
	oraRe3164  = regexp.MustCompile(`(?s)^(?:<\d{1,3}>)?([A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d|\d{4}-\d\d-\d\dT\S+) (\S+) (.*)$`)
	oraUnified = regexp.MustCompile(`(?s)^\s*(?:Oracle\s+)?Unified Audit\[(\d+)\]: LENGTH: '(\d+)' (.*)$`)
	oraTrad    = regexp.MustCompile(`(?s)^\s*(?:Oracle\s+)?Audit\[(\d+)\]: LENGTH : '(\d+)' (.*)$`)
	oraTradOS  = regexp.MustCompile(`(?s)^\s*(?:Oracle\s+)?(?:Unified )?Audit\[(\d+)\]: LENGTH: "(\d+)" (.*)$`)
	oraOSKey   = regexp.MustCompile(`^([A-Z$_]+):\[(\d+)\] "`)
	oraField   = regexp.MustCompile(`^([A-Z_]+):"([^"]*)" ?`)
)

// oracleNow: there is no year in the RFC 3164 header; pinned in tests.
var oracleNow = time.Now

var oracleMonths = map[string]time.Month{"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6, "Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12}

// oracleSyslogHeader: separates the event moment (UTC), the sending machine name and the message from the syslog header.
func oracleSyslogHeader(s string) (ts time.Time, host, msg string, ok bool, shifted bool) {
	if m := oraRe5424.FindStringSubmatch(s); m != nil {
		t, err := time.Parse(time.RFC3339Nano, m[1])
		if err != nil {
			return time.Time{}, "", "", false, false
		}
		return t.UTC(), nilHost(m[2]), m[3], true, false
	}
	if m := oraRe3164.FindStringSubmatch(s); m != nil {
		if strings.Contains(m[1], "T") {
			t, err := time.Parse(time.RFC3339Nano, m[1])
			if err != nil {
				return time.Time{}, "", "", false, false
			}
			return t.UTC(), nilHost(m[2]), m[3], true, false
		}
		mon, ok2 := oracleMonths[m[1][:3]]
		if !ok2 {
			return time.Time{}, "", "", false, false
		}
		day, _ := strconv.Atoi(strings.TrimSpace(m[1][4:6]))
		hh, _ := strconv.Atoi(m[1][7:9])
		mm, _ := strconv.Atoi(m[1][10:12])
		ss, _ := strconv.Atoi(m[1][13:15])
		now := oracleNow().UTC()
		t := time.Date(now.Year(), mon, day, hh, mm, ss, 0, time.UTC)
		if t.After(now.Add(36 * time.Hour)) { // if a December line is read in January, the previous year
			t = t.AddDate(-1, 0, 0)
		}
		z := oracleZoneless(t, now)
		return z, nilHost(m[2]), m[3], true, !z.Equal(t)
	}
	return time.Time{}, "", "", false, false
}

// oracleZoneless: the RFC 3164 time has no zone (the sending machine's local time) and was read as UTC: the event of a database east of UTC then appears hours
// LATER (lab E2E: +3 hours for +03:00). Oracle's syslog record carries no time of its own; if the header time falls in the future (more than 5 minutes ahead of now)
// the difference is rounded to the nearest 15 minutes and subtracted: the event never stays in the future. Zones to the west (the event appears in the past) cannot be distinguished
// (it is indistinguishable from late delivery) and are left as they are; for this RFC 5424 or RSYSLOG_ForwardFormat is used (guide).
func oracleZoneless(t, now time.Time) time.Time {
	d := t.Sub(now)
	if d <= 5*time.Minute || d > 15*time.Hour {
		return t
	}
	q := 15 * time.Minute
	return t.Add(-((d + q/2) / q) * q)
}

// oracleLengthOK: LENGTH is the length of the record text after the "LENGTH: 'n' " prefix (including the trailing space; the transport may have trimmed it).
func oracleLengthOK(rest string, declared int) bool {
	for _, n := range []int{len(rest), len([]rune(rest))} {
		if n == declared || n == declared-1 {
			return true
		}
		if n == declared+1 && strings.HasSuffix(rest, " ") { // 18c counts the record without its trailing space (real XE 18.4, 2.0.115)
			return true
		}
	}
	return false
}

// oracleWriteSeen: recent write records (session + statement + object) to eliminate the implicit SELECT row that follows right after an UPDATE/DELETE row.
var oracleWriteSeen = struct {
	sync.Mutex
	m map[string]time.Time
}{m: map[string]time.Time{}}

func oracleRememberWrite(key string) {
	oracleWriteSeen.Lock()
	defer oracleWriteSeen.Unlock()
	if len(oracleWriteSeen.m) > 8192 {
		oracleWriteSeen.m = map[string]time.Time{}
	}
	oracleWriteSeen.m[key] = time.Now()
}

func oracleWasWrite(key string) bool {
	oracleWriteSeen.Lock()
	defer oracleWriteSeen.Unlock()
	t, ok := oracleWriteSeen.m[key]
	return ok && time.Since(t) < time.Minute
}

// parseOracleUnifiedSyslogMsg: the "Unified Audit[pid]: LENGTH: ..." message (header stripped). host/ts from the header.
func parseOracleUnifiedSyslogMsg(msg, host string, ts time.Time) (RawLog, oracleKind) {
	m := oraUnified.FindStringSubmatch(msg)
	if m == nil {
		return RawLog{}, oracleUnknown
	}
	declared, _ := strconv.Atoi(m[2])
	rest := m[3]
	if !oracleLengthOK(rest, declared) {
		return RawLog{}, oracleUnknown // truncated or corrupt record: stays visible in the queue
	}
	f := map[string]string{}
	for p := rest; strings.TrimSpace(p) != ""; {
		fm := oraField.FindStringSubmatch(p)
		if fm == nil {
			return RawLog{}, oracleUnknown
		}
		f[fm[1]] = fm[2]
		p = p[len(fm[0]):]
	}
	for _, k := range []string{"ACTION", "RETCODE", "DBUSER", "SESID", "ENTRYID", "STMTID"} {
		if _, ok := f[k]; !ok {
			return RawLog{}, oracleUnknown
		}
	}
	action, err := strconv.Atoi(f["ACTION"])
	if err != nil {
		return RawLog{}, oracleUnknown
	}
	name, ok := oracleActionNames[action]
	if !ok {
		name = "ACTION " + f["ACTION"]
	}
	verb := oracleVerb(name)
	ret, _ := strconv.Atoi(f["RETCODE"])
	var raw RawLog
	raw.SqlTimestamp = ts.Format("2006-01-02 15:04:05.000")
	raw.ServerHostname = host
	raw.DbUser = f["DBUSER"]
	raw.CurrentDbUser = f["CURUSER"]
	raw.SessionId = f["SESID"]
	object := f["OBJNAME"]
	if object != "" && f["SCHEMA"] != "" {
		object = f["SCHEMA"] + "." + object
	}
	raw.Objects = object
	if verb == "CREATE INDEX" && oracleSysIndex.MatchString(f["OBJNAME"]) {
		return RawLog{}, oracleSkip
	}
	// Implicit SELECT: if a write row was seen right before for the same session+statement+object (UPDATE/DELETE/MERGE/INSERT).
	key := host + "|" + f["SESID"] + "|" + f["STMTID"] + "|" + object
	switch verb {
	case "UPDATE", "DELETE", "MERGE", "INSERT":
		oracleRememberWrite(key)
	case "SELECT":
		if oracleWasWrite(key) {
			return RawLog{}, oracleSkip
		}
	}
	oracleFill(&raw, verb, ret, false)
	extra := map[string]string{"entry_id": f["ENTRYID"], "statement_id": f["STMTID"], "action": f["ACTION"]}
	if v := f["DBID"]; v != "" && v != "0" {
		extra["dbid"] = v
	}
	if v := f["PDB_GUID"]; v != "" {
		extra["pdb_guid"] = v
	}
	if v := f["CLIENTID"]; v != "" {
		extra["client_identifier"] = v
	}
	if b, err := json.Marshal(extra); err == nil {
		raw.AdditionalInfo = string(b)
	}
	return raw, oracleEvent
}

// parseOracleTraditionalMsg: the traditional "Audit[pid]: LENGTH : 'n' ACTION :[len] '...' DATABASE USER:[len] '...' PRIVILEGE :[len] '...' CLIENT USER:[len] '...'
// CLIENT TERMINAL:[len] '...' STATUS:[len] '...' DBID:[len] '...'" line. Values are read with the length in square brackets (quoted or unquoted).
func parseOracleTraditionalMsg(msg, host string, ts time.Time) (RawLog, oracleKind) {
	m := oraTrad.FindStringSubmatch(msg)
	if m == nil {
		return RawLog{}, oracleUnknown
	}
	rest := m[3]
	vals := map[string]string{}
	// 18c/21c SYSDBA records also carry the SESSIONID, USERHOST, CLIENT ADDRESS and ACTION NUMBER fields after DBID (real XE 18/21, 2.0.115); in 11g
	// it ends at DBID. The fields must come in this order and complete: any other arrangement is not recognised.
	for i, key := range []string{"ACTION :", "DATABASE USER:", "PRIVILEGE :", "CLIENT USER:", "CLIENT TERMINAL:", "STATUS:", "DBID:", "SESSIONID:", "USERHOST:", "CLIENT ADDRESS:", "ACTION NUMBER:"} {
		rest = strings.TrimLeft(rest, " ")
		if !strings.HasPrefix(rest, key) {
			if i == 6 || i == 7 { // DBID (older versions) or the group of four extra fields (11g) may be absent
				break
			}
			return RawLog{}, oracleUnknown // a missing required field, or an incomplete group
		}
		rest = rest[len(key):]
		if !strings.HasPrefix(rest, "[") {
			return RawLog{}, oracleUnknown
		}
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return RawLog{}, oracleUnknown
		}
		n, err := strconv.Atoi(rest[1:end])
		if err != nil || n < 0 {
			return RawLog{}, oracleUnknown
		}
		rest = strings.TrimLeft(rest[end+1:], " ")
		quoted := strings.HasPrefix(rest, "'")
		if quoted {
			rest = rest[1:]
		}
		rb := []rune(rest)
		if len(rb) < n {
			return RawLog{}, oracleUnknown
		}
		vals[key] = string(rb[:n])
		rest = string(rb[n:])
		if quoted {
			if !strings.HasPrefix(rest, "'") {
				return RawLog{}, oracleUnknown
			}
			rest = rest[1:]
		}
	}
	if strings.TrimSpace(rest) != "" {
		return RawLog{}, oracleUnknown
	}
	statusN, err := strconv.Atoi(strings.TrimSpace(vals["STATUS:"]))
	if err != nil {
		return RawLog{}, oracleUnknown
	}
	action := strings.TrimSpace(vals["ACTION :"])
	var raw RawLog
	raw.SqlTimestamp = ts.Format("2006-01-02 15:04:05.000")
	raw.ServerHostname = host
	raw.DbUser = vals["DATABASE USER:"]
	raw.OsUser = vals["CLIENT USER:"]
	raw.ClientWrkstn = vals["CLIENT TERMINAL:"]
	extra := map[string]string{}
	if p := strings.TrimSpace(vals["PRIVILEGE :"]); p != "" {
		extra["privilege"] = p
	}
	if d := strings.TrimSpace(vals["DBID:"]); d != "" {
		extra["dbid"] = d
	}
	if v := strings.TrimSpace(vals["SESSIONID:"]); v != "" && v != "0" && v != "4294967295" { // 4294967295 = placeholder of a SYSDBA session
		raw.SessionId = v
	}
	if v := strings.TrimSpace(vals["USERHOST:"]); v != "" {
		raw.ClientHostname = v
	}
	if v := strings.TrimSpace(vals["CLIENT ADDRESS:"]); v != "" {
		if m := oracleClientHost.FindStringSubmatch(v); m != nil && isIPLiteral(strings.TrimSpace(m[1])) {
			raw.ClientIp = strings.TrimSpace(m[1])
		} else if isIPLiteral(v) {
			raw.ClientIp = v
		}
		if m := oracleClientPort.FindStringSubmatch(v); m != nil {
			raw.ClientPort = m[1]
		}
	}
	if v := strings.TrimSpace(vals["ACTION NUMBER:"]); v != "" {
		extra["action"] = v
	}
	// ACTION: "CONNECT" for login; for audited statements the text of the statement.
	au := strings.ToUpper(action)
	switch au {
	case "CONNECT", "LOGON":
		oracleFill(&raw, "LOGON", statusN, false)
	case "LOGOFF", "DISCONNECT":
		oracleFill(&raw, "LOGOFF", statusN, false)
	default:
		if action == "" {
			return RawLog{}, oracleUnknown
		}
		raw.SqlQuery = action
		verb := sqlFirstWordUpper(action)
		if verb == "" {
			return RawLog{}, oracleUnknown
		}
		oracleFill(&raw, verb, statusN, true)
		raw.Verb = verb
	}
	if b, err := json.Marshal(extra); err == nil && len(extra) > 0 {
		raw.AdditionalInfo = string(b)
	}
	return raw, oracleEvent
}

// oracleOSAuditKeys: the fields known to a line that goes to syslog with audit_trail=OS (real 11g XE, 2.0.115). Any other key makes the line unrecognised.
var oracleOSAuditKeys = map[string]bool{
	"SESSIONID": true, "ENTRYID": true, "STATEMENT": true, "USERID": true, "USERHOST": true, "TERMINAL": true, "ACTION": true, "RETURNCODE": true,
	"OBJ$CREATOR": true, "OBJ$NAME": true, "COMMENT$TEXT": true, "OS$USERID": true, "DBID": true, "PRIV$USED": true, "CURRENT_USER": true,
	// Real 11g XE (2.0.115 live verification): the extra fields of GRANT/REVOKE/AUDIT/NOAUDIT and LOGOFF records.
	"AUTH$GRANTEE": true, "SYS$OPTIONS": true, "OBJ$PRIVILEGES": true,
	"LOGOFF$PREAD": true, "LOGOFF$LREAD": true, "LOGOFF$LWRITE": true, "LOGOFF$DEAD": true, "SESSIONCPU": true,
}

// parseOracleOSAuditMsg: audit_trail=OS format: `Audit[pid]: LENGTH: "n" SESSIONID:[6] "100022" ENTRYID:[1] "1" STATEMENT:[1] "3" USERID:[3] "APP" ... ACTION:[1] "3"
// RETURNCODE:[1] "0" OBJ$CREATOR:[3] "SYS" OBJ$NAME:[4] "DUAL" OS$USERID:[6] "oracle" DBID:[10] "..."`. Values are read with [length] (COMMENT$TEXT itself contains double
// quotes). ACTION is a number (AUDIT_ACTIONS); there is NO SQL text in this format: the event is written with the object and marked with qs_no_sql_text.
func parseOracleOSAuditMsg(msg, host string, ts time.Time) (RawLog, oracleKind) {
	m := oraTradOS.FindStringSubmatch(msg)
	if m == nil {
		return RawLog{}, oracleUnknown
	}
	rest := strings.TrimSpace(m[3])
	f := map[string]string{}
	for rest != "" {
		km := oraOSKey.FindStringSubmatch(rest)
		if km == nil || !oracleOSAuditKeys[km[1]] {
			return RawLog{}, oracleUnknown
		}
		n, _ := strconv.Atoi(km[2])
		rb := []rune(rest[len(km[0]):])
		if len(rb) < n+1 || rb[n] != '"' {
			return RawLog{}, oracleUnknown // truncated or corrupt record
		}
		if _, dup := f[km[1]]; dup {
			return RawLog{}, oracleUnknown
		}
		f[km[1]] = string(rb[:n])
		rest = strings.TrimLeft(string(rb[n+1:]), " ")
	}
	for _, k := range []string{"SESSIONID", "ENTRYID", "USERID", "ACTION", "RETURNCODE"} {
		if _, ok := f[k]; !ok {
			return RawLog{}, oracleUnknown
		}
	}
	action, err := strconv.Atoi(f["ACTION"])
	if err != nil {
		return RawLog{}, oracleUnknown
	}
	ret, err := strconv.Atoi(f["RETURNCODE"])
	if err != nil {
		return RawLog{}, oracleUnknown
	}
	name, ok := oracleActionNames[action]
	if !ok {
		name = "ACTION " + f["ACTION"]
	}
	verb := oracleVerb(name)
	object := f["OBJ$NAME"]
	if verb == "CREATE INDEX" && oracleSysIndex.MatchString(object) {
		return RawLog{}, oracleSkip
	}
	if object != "" && f["OBJ$CREATOR"] != "" {
		object = f["OBJ$CREATOR"] + "." + object
	}
	var raw RawLog
	raw.SqlTimestamp = ts.Format("2006-01-02 15:04:05.000")
	raw.ServerHostname = host
	raw.DbUser = f["USERID"]
	raw.CurrentDbUser = f["CURRENT_USER"]
	raw.OsUser = f["OS$USERID"]
	raw.ClientHostname = f["USERHOST"]
	raw.ClientWrkstn = f["TERMINAL"]
	raw.SessionId = f["SESSIONID"]
	raw.Objects = object
	if m := oracleClientHost.FindStringSubmatch(f["COMMENT$TEXT"]); m != nil && isIPLiteral(strings.TrimSpace(m[1])) {
		raw.ClientIp = strings.TrimSpace(m[1])
	}
	if m := oracleClientPort.FindStringSubmatch(f["COMMENT$TEXT"]); m != nil {
		raw.ClientPort = m[1]
	}
	oracleFill(&raw, verb, ret, false)
	extra := map[string]string{"entry_id": f["ENTRYID"], "action": f["ACTION"], "audit_trail": "os"}
	if v := f["STATEMENT"]; v != "" {
		extra["statement_id"] = v
	}
	if v := f["DBID"]; v != "" && v != "0" {
		extra["dbid"] = v
	}
	if v := f["PRIV$USED"]; v != "" {
		extra["priv_used"] = v
	}
	if v := f["AUTH$GRANTEE"]; v != "" {
		extra["auth_grantee"] = v
	}
	if v := f["SYS$OPTIONS"]; v != "" {
		extra["sys_options"] = v
	}
	if v := f["OBJ$PRIVILEGES"]; v != "" {
		extra["obj_privileges"] = v
	}
	if raw.RequestType == "DB_SQL" {
		extra["qs_no_sql_text"] = "true" // this format never carries the statement text (audit_trail=DB,EXTENDED or the export job does)
	}
	if b, err := json.Marshal(extra); err == nil {
		raw.AdditionalInfo = string(b)
	}
	return raw, oracleEvent
}

// parseOracleSyslogLine: is a syslog/Filebeat line with a header an Oracle audit record? peer = the remote end of the connection (if the header has no server name).
func parseOracleSyslogLine(line, peer string) (RawLog, oracleKind) {
	line = rsyslogUnescaper.Replace(strings.TrimRight(line, "\r\n"))
	ts, host, msg, ok, shifted := oracleSyslogHeader(line)
	if !ok {
		return RawLog{}, oracleUnknown
	}
	host = firstNonEmpty(host, peer)
	var raw RawLog
	var kind oracleKind
	if raw, kind = parseOracleUnifiedSyslogMsg(msg, host, ts); kind == oracleUnknown {
		if raw, kind = parseOracleTraditionalMsg(msg, host, ts); kind == oracleUnknown {
			raw, kind = parseOracleOSAuditMsg(msg, host, ts)
		}
	}
	if kind != oracleEvent {
		return RawLog{}, kind
	}
	raw.RawPayload = line
	raw.IsParsed = true
	if shifted { // the RFC 3164 time stayed in the future: the zone offset was subtracted, mark it
		info := map[string]string{}
		if raw.AdditionalInfo != "" {
			_ = json.Unmarshal([]byte(raw.AdditionalInfo), &info)
		}
		info["qs_time_zone_assumed"] = "true"
		if b, err := json.Marshal(info); err == nil {
			raw.AdditionalInfo = string(b)
		}
	}
	h := sha256.Sum256([]byte(line))
	raw.Signature = hex.EncodeToString(h[:])
	return raw, oracleEvent
}

// parseOracleSyslog: the syslog payload Vector did not recognise (hook: appendDecoded). The source of the returned event is "syslog:<peer>".
func parseOracleSyslog(payload, peer string) (RawLog, oracleKind) {
	raw, kind := parseOracleSyslogLine(payload, peer)
	if kind != oracleEvent {
		return RawLog{}, kind
	}
	raw.LogSource = "syslog"
	if peer != "" {
		raw.LogSource = "syslog:" + peer
	}
	return raw, kind
}

// oracleFilebeatEvent: a Filebeat text line (syslog file) or an export JSON. The second return is "handled".
func oracleFilebeatEvent(inner, host, source string, base RawLog, isJSON bool) (RawLog, bool) {
	var ev RawLog
	var kind oracleKind
	if isJSON {
		kind = mapOracleExport(inner, host, &ev)
	} else {
		ev, kind = parseOracleSyslogLine(inner, "")
		if kind == oracleEvent && ev.ServerHostname == "" {
			ev.ServerHostname = host
		}
	}
	switch kind {
	case oracleEvent:
		ev.ReceivedAt, ev.SenderIp, ev.LogSource, ev.Source = base.ReceivedAt, base.SenderIp, source, source
		ev.AffectedTables = base.AffectedTables
		ev.IsParsed = true
		if ev.ServerHostname == "" {
			ev.ServerHostname = host
		}
		return ev, true
	case oracleSkip:
		countDrop(DropKindBuiltin, oracleDropImplicit, 1)
		base.Ignored, base.IsParsed = true, true
		return base, true
	}
	return base, false
}

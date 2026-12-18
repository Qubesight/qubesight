// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SAP HANA audit record on a self-managed server and on RISE with SAP. The three sources were verified on a REAL HANA 2.00.088
// (docs/testing/2.0.115/hana-real.md):
//  1. SYSLOGPROTOCOL: one line = one record, ";" delimited, 55 fields (the 38 fields in the documentation + empty XSA fields). The field order is that of the SAP HANA Security Guide
//     section "Audit Trail Layout for Trail Target CSV and SYSLOG": 1 event time, 2 service, 3 host, 4 SID, 5 instance no, 6 port,
//     7 database name, 8 client IP, 9 client name, 10 client process no, 11 client port, 12 policy, 13 audit level, 14 action, 15 session user,
//     16 target schema, 17 target object, 18 privilege, 19 grantable, 20 role, 21 target user, 22 action status, 23 component, 24 section, 25 parameter,
//     26 old value, 27 new value, 28 comment, 29 executed statement, 30 session no, 31 application user, 32 role schema, 33 grantee schema,
//     34 origin database, 35 origin user, 36 XS application user, 37 application name, 38 statement user, 39+ empty.
//  2. CSVTEXTFILE: 54 fields, DIFFERENT from the layout in the documentation: there is no database name and the old value is in field 50 (the hanaCSVToCanonical mapping).
//  3. Export job (tools/audit-export/hana): a SYS.AUDIT_LOG row, JSON with HANA's own column names (CSTABLE; needs only SQL access).
// Recognition is done by STRUCTURE, not by the number of fields (a real record has 55/54 fields; trailing fields are ignored): a timestamp, a separate audit
// LEVEL field (INFO/WARNING/ERROR/CRITICAL/ALERT/EMERGENCY), action status SUCCESSFUL/UNSUCCESSFUL, instance no + port numeric, and (if not truncated) the session
// no must be numeric; if none holds the line is NOT RECOGNISED (fields are not guessed). The parser supports a double-quoted field ("" = quote);
// a statement containing an unquoted ";" shifts the session number to a non-numeric place and the line is not recognised.
// TIME: HANA writes its server's LOCAL time and appends a plain "Z" (in CSV there is no zone at all). So "Z" and a zoneless stamp are read with the offset of the
// transport layer (RFC 5424 header, Filebeat event.timezone); if there is no offset at all the stamp is taken as is (UTC) and the event is marked with qs_time_zone_assumed.
// If the record has an explicit numeric offset (+02:00) it wins. In an export row the offset is the QS_UTC_OFFSET_SECONDS supplied by the job itself (HANA's own time).

var hanaLevels = map[string]bool{"INFO": true, "WARNING": true, "ERROR": true, "CRITICAL": true, "ALERT": true, "EMERGENCY": true}

var (
	hanaTimeRe  = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2})(\.\d{1,9})?(Z|[+-]\d{2}:?\d{2})?$`)
	hanaDigits  = regexp.MustCompile(`^\d{1,10}$`)
	hanaSyslogH = regexp.MustCompile(`(?s)^<\d{1,3}>[1-9]\d? (\S+) (\S+) \S+ \S+ \S+ (?:-|(?:\[[^\]]*\])+) ?(.*)$`)
	hanaSyslog3 = regexp.MustCompile(`(?s)^<\d{1,3}>(?:[A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d|(\d{4}-\d\d-\d\dT\S+)) (\S+) (?:[^\s:\[\]]+(?:\[\d+\])?: ?)?(.*)$`)
)

// hanaSplit: splits by ";"; a field starting with a double quote is read up to the closing quote ("" = quote). open: the last field's quote was not closed (truncated record).
func hanaSplit(s string) (fields []string, open bool) {
	i := 0
	for {
		if i < len(s) && s[i] == '"' {
			var b strings.Builder
			j := i + 1
			closed := false
			for j < len(s) {
				if s[j] == '"' {
					if j+1 < len(s) && s[j+1] == '"' {
						b.WriteByte('"')
						j += 2
						continue
					}
					closed = true
					j++
					break
				}
				b.WriteByte(s[j])
				j++
			}
			if !closed {
				return append(fields, b.String()), true
			}
			if j < len(s) && s[j] != ';' { // a non-separator after the closing quote: the quote is part of the field, read it plainly
				k := strings.IndexByte(s[i:], ';')
				if k < 0 {
					return append(fields, s[i:]), false
				}
				fields = append(fields, s[i:i+k])
				i += k + 1
				continue
			}
			fields = append(fields, b.String())
			if j >= len(s) {
				return fields, false
			}
			i = j + 1
			continue
		}
		k := strings.IndexByte(s[i:], ';')
		if k < 0 {
			return append(fields, s[i:]), false
		}
		fields = append(fields, s[i:i+k])
		i += k + 1
	}
}

// hanaLoc: the time rule of the transport layer (RFC 5424 header offset, Filebeat event.timezone) -> time zone; nil (UTC) if it cannot be resolved.
func hanaLoc(zone string) *time.Location {
	zone = strings.TrimSpace(zone)
	if zone == "" || strings.EqualFold(zone, "Z") || strings.EqualFold(zone, "UTC") {
		return nil
	}
	if zone[0] == '+' || zone[0] == '-' {
		d := strings.ReplaceAll(zone[1:], ":", "")
		if len(d) == 4 {
			if n, err := strconv.Atoi(d); err == nil {
				off := (n/100*60 + n%100) * 60
				if zone[0] == '-' {
					off = -off
				}
				return time.FixedZone(zone, off)
			}
		}
		return nil
	}
	if l, err := time.LoadLocation(zone); err == nil {
		return l
	}
	return nil
}

// parseHanaTime: HANA timestamp. If the record has an explicit numeric offset it is used; a plain "Z" or a zoneless stamp is read with the transport zone loc (HANA writes local
// time with "Z"). assumed: the zone is unknown (loc == nil), the stamp was taken as UTC.
func parseHanaTime(s string, loc *time.Location) (t time.Time, assumed, ok bool) {
	m := hanaTimeRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return time.Time{}, false, false
	}
	l := time.UTC
	if z := m[4]; z != "" && !strings.EqualFold(z, "Z") {
		fl := hanaLoc(z)
		if fl == nil {
			if d := strings.ReplaceAll(z[1:], ":", ""); d != "0000" {
				return time.Time{}, false, false
			}
			fl = time.UTC
		}
		l = fl
	} else if loc != nil {
		l = loc
	} else {
		assumed = true
	}
	tt, err := time.ParseInLocation("2006-01-02 15:04:05", m[1]+" "+m[2], l)
	if err != nil {
		return time.Time{}, false, false
	}
	if m[3] != "" {
		ns, _ := strconv.Atoi((m[3][1:] + "000000000")[:9])
		tt = tt.Add(time.Duration(ns))
	}
	return tt, assumed, true
}

// hanaTransportLoc: the time zone of the transport layer (Filebeat event.timezone or the RFC 5424 header offset). time.UTC if explicitly UTC (known), nil if empty (unknown).
func hanaTransportLoc(zone string) *time.Location {
	zone = strings.TrimSpace(zone)
	if strings.EqualFold(zone, "Z") || strings.EqualFold(zone, "UTC") || zone == "+00:00" || zone == "+0000" || zone == "-00:00" {
		return time.UTC
	}
	return hanaLoc(zone)
}

// hanaCSVToCanonical: converts a 54-field CSV record into the syslog (documented) order. CSV: 7 client IP ... 25 new value, 26 comment, 27 statement,
// 28 session no ... 36 statement user, 50 old value; there is no database name field. syslog n -> CSV n-1 (8..25), n-2 (27..38), 26 -> CSV 50.
func hanaCSVToCanonical(c []string) []string {
	g := make([]string, 38)
	for n := 1; n <= 6; n++ {
		g[n-1] = c[n-1]
	}
	for n := 8; n <= 38; n++ {
		var i int
		switch {
		case n <= 25:
			i = n - 2
		case n == 26:
			i = 49
		default:
			i = n - 3
		}
		if i < len(c) {
			g[n-1] = c[i]
		}
	}
	return g
}

// hanaRec: 1-based field access in the documented (syslog) order; a missing field in a truncated record is empty.
type hanaRec struct{ f []string }

func (r hanaRec) at(n int) string {
	if n < 1 || n > len(r.f) {
		return ""
	}
	return strings.TrimSpace(r.f[n-1])
}

func hanaInfoJSON(kv [][2]string) string {
	m := map[string]string{}
	for _, p := range kv {
		if p[1] != "" {
			m[p[0]] = p[1]
		}
	}
	if len(m) == 0 {
		return ""
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func hanaStatusOK(s string) bool {
	s = strings.ToUpper(strings.TrimSpace(s))
	return s == "SUCCESSFUL" || s == "UNSUCCESSFUL"
}

// parseSelfManagedHanaLine: a single HANA audit record with the syslog header stripped (syslog layout or CSV layout; a file line). loc: the transport zone in which the timestamp is
// read (nil = unknown: treated as UTC and the event is marked). Returns: pgServerEvent or pgServerUnknown (not a HANA record / could not be
// parsed safely). HANA has no "noise" class (the audit path carries only audit records); pgServerSkip is therefore not returned.
func parseSelfManagedHanaLine(line string, loc *time.Location) (RawLog, pgServerKind) {
	// rsyslog's %msg% field starts with a space in a message coming from the local socket (imuxsock/syslog()) (real HANA: two spaces).
	line = strings.TrimLeft(strings.TrimRight(line, "\r\n"), " ")
	if len(line) < 40 || strings.Count(line, ";") < 21 || !hanaTimeRe.MatchString(line[:strings.IndexByte(line, ';')]) {
		return RawLog{}, pgServerUnknown
	}
	f, open := hanaSplit(line)
	if len(f) < 22 {
		return RawLog{}, pgServerUnknown
	}
	if raw, kind := hanaFromFields(f, open, loc); kind == pgServerEvent {
		return raw, kind
	}
	// A statement containing an unquoted ";" ("... VALUES ('a;b')") shifts the fields. The fixed fields up to the statement are read from the left end, the fixed fields after the statement
	// from the right end; everything in between is the statement. Only if the total number of fields EXCEEDS the layout's count and the fixed fields are validated (time, known status, level, numeric
	// fields, session no); if both layouts fit or the number of fields is insufficient the line is not recognised.
	// 2.0.116 (lab test): a full 55-field record (26 fixed fields after the statement) also "fits" the 22-field tail when the extra fields it would pull into
	// the statement are empty, so two candidates validated and the line was refused. The session id sits right after the statement: only the right
	// combination has a number there, the shifted one finds an empty or foreign field. When exactly one candidate carries a numeric session id it wins.
	var found, foundSID RawLog
	n, nSID := 0, 0
	for _, lay := range hanaLayouts {
		for _, tail := range hanaTails {
			if len(f) <= lay.stmt+1+tail {
				continue
			}
			merged := append(append(append([]string{}, f[:lay.stmt]...), strings.Join(f[lay.stmt:len(f)-tail], ";")), f[len(f)-tail:]...)
			if raw, kind := hanaFromFields(merged, open, loc); kind == pgServerEvent && lay.matches(merged) {
				found, n = raw, n+1
				if hanaDigits.MatchString(raw.SessionId) {
					foundSID, nSID = raw, nSID+1
				}
			}
		}
	}
	if n == 1 {
		return found, pgServerEvent
	}
	if nSID == 1 {
		return foundSID, pgServerEvent
	}
	return RawLog{}, pgServerUnknown
}

// hanaLayouts: zero-based position of the statement field. Syslog layout: level is field 13, status field 22, statement 29; CSV layout: level 12, status 21, statement 28.
// hanaTails: number of fixed fields after the statement (22 on real servers; 26 in the full documented layout).
var (
	hanaLayouts = []hanaLayout{{stmt: 28, level: 12, status: 21}, {stmt: 27, level: 11, status: 20}}
	hanaTails   = []int{22, 26}
)

type hanaLayout struct{ stmt, level, status int }

func (l hanaLayout) matches(f []string) bool {
	return len(f) > l.stmt && hanaLevels[strings.ToUpper(strings.TrimSpace(f[l.level]))] && hanaStatusOK(f[l.status])
}

func hanaFromFields(f []string, open bool, loc *time.Location) (RawLog, pgServerKind) {
	if len(f) < 22 {
		return RawLog{}, pgServerUnknown
	}
	// Layout (by STRUCTURE): in the syslog layout the audit level is field 13 and status 22; in the CSV layout level is field 12 and status 21.
	var rec hanaRec
	var truncated bool
	switch {
	case hanaLevels[strings.ToUpper(strings.TrimSpace(f[12]))] && hanaStatusOK(f[21]):
		rec = hanaRec{f: f}
		truncated = open || len(f) == 29 // the statement is the last field (no session no) or its quote is open
	case hanaLevels[strings.ToUpper(strings.TrimSpace(f[11]))] && hanaStatusOK(f[20]):
		rec = hanaRec{f: hanaCSVToCanonical(f)}
		truncated = open || len(f) == 27
	default:
		return RawLog{}, pgServerUnknown
	}
	return hanaFinish(rec, f[0], loc, truncated, "")
}

// hanaFinish: common validation + event building (fields in canonical order). zone: in an export row HANA's own UTC offset ("" = use loc).
func hanaFinish(rec hanaRec, timeStr string, loc *time.Location, truncated bool, extra string) (RawLog, pgServerKind) {
	status := strings.ToUpper(rec.at(22))
	if status != "SUCCESSFUL" && status != "UNSUCCESSFUL" {
		return RawLog{}, pgServerUnknown
	}
	if !hanaDigits.MatchString(rec.at(5)) || !hanaDigits.MatchString(rec.at(6)) {
		return RawLog{}, pgServerUnknown
	}
	action := strings.ToUpper(rec.at(14))
	if action == "" {
		return RawLog{}, pgServerUnknown
	}
	ts, assumed, ok := parseHanaTime(timeStr, loc)
	if !ok {
		return RawLog{}, pgServerUnknown
	}
	if !truncated {
		if sid := rec.at(30); sid != "" && !hanaDigits.MatchString(sid) { // an unquoted ";" in the statement has shifted the fields
			return RawLog{}, pgServerUnknown
		}
	}
	stmt := ""
	if len(rec.f) >= 29 {
		stmt = strings.TrimSpace(rec.f[28])
	}
	_ = extra
	raw, kind := hanaBuild(rec, ts, assumed, truncated, action, status, stmt)
	return raw, kind
}

func hanaBuild(rec hanaRec, ts time.Time, assumed, truncated bool, action, status, stmt string) (RawLog, pgServerKind) {
	failed := status == "UNSUCCESSFUL"
	dbUser := rec.at(15)
	if failed && dbUser == "" && (action == "CONNECT" || action == "VALIDATE USER") {
		dbUser = rec.at(21) // the session user is empty on a failed login; the attempted user is in the target user field
	}
	raw := RawLog{
		SqlTimestamp: ts.UTC().Format("2006-01-02 15:04:05.000"), IsParsed: true,
		ServerType: "HANA", Vendor: "SAP", Product: "SAP HANA", DbProtocol: "hana",
		ServerHostname: rec.at(3), ServiceName: rec.at(2), ServerPort: rec.at(6),
		ClientIp: rec.at(8), ClientHostname: rec.at(9), ProcessId: rec.at(10), ClientPort: rec.at(11),
		DbUser: dbUser, AppUserName: rec.at(31), SessionId: rec.at(30), SourceProgram: rec.at(37),
		RuleDescription: "hana audit " + action, Verb: action, Succeeded: map[bool]string{true: "FALSE", false: "TRUE"}[failed],
		DbName: firstNonEmpty(rec.at(7), rec.at(34), rec.at(4)),
	}
	schema, object := rec.at(16), rec.at(17)
	if object != "" {
		raw.Objects = object
		if schema != "" {
			raw.Objects = schema + "." + object
		}
	}
	if failed {
		raw.Error = action + " UNSUCCESSFUL"
		if c := rec.at(28); c != "" {
			raw.Error += ": " + c
		}
	}
	raw.AdditionalInfo = hanaInfoJSON([][2]string{
		{"hana_sid", rec.at(4)}, {"hana_instance", rec.at(5)}, {"hana_audit_level", strings.ToUpper(rec.at(13))}, {"hana_policy", rec.at(12)},
		{"hana_origin_database", rec.at(34)}, {"hana_origin_user", rec.at(35)}, {"hana_xs_user", rec.at(36)}, {"hana_statement_user", rec.at(38)},
		{"hana_privilege", rec.at(18)}, {"hana_grantable", rec.at(19)}, {"hana_role", rec.at(20)}, {"hana_role_schema", rec.at(32)},
		{"hana_grantee_schema", rec.at(33)}, {"hana_target_user", rec.at(21)}, {"hana_comment", rec.at(28)},
		{"qs_statement_truncated", map[bool]string{true: "true"}[truncated]}, {"qs_time_zone_assumed", map[bool]string{true: "true"}[assumed]},
	})

	isDDL := func(a string) bool {
		for _, p := range []string{"CREATE ", "ALTER ", "DROP ", "TRUNCATE ", "RENAME ", "COMMENT ", "IMPORT", "EXPORT"} {
			if strings.HasPrefix(a, p) {
				return true
			}
		}
		return false
	}
	isUserRole := strings.Contains(action, " USER") || strings.Contains(action, " ROLE") || strings.Contains(action, " PRIVILEGE") ||
		strings.HasPrefix(action, "GRANT") || strings.HasPrefix(action, "REVOKE")
	switch {
	case action == "CONNECT" || action == "VALIDATE USER" && failed:
		raw.RequestType, raw.QueryCategory = "SESSION_CONNECT", "AUTH"
		if failed {
			raw.Verb = "FAILED_CONNECT"
			raw.RuleDescription = "hana failed login"
		} else {
			raw.Verb = "CONNECT"
		}
	case action == "DISCONNECT":
		raw.RequestType, raw.QueryCategory, raw.Succeeded = "SESSION_DISCONNECT", "AUTH", ""
	case action == "VALIDATE USER":
		raw.RequestType, raw.QueryCategory = "DB_ACCESS", "AUTH"
	case action == "SYSTEM CONFIGURATION CHANGE":
		raw.RequestType, raw.QueryCategory, raw.ObjectType = "DB_SQL", "ADMIN", "PARAMETER"
		sec, par := rec.at(24), rec.at(25)
		raw.Objects = strings.Trim(sec+"."+par, ".")
		raw.RuleDescription = "hana parameter changed: " + raw.Objects
		raw.AdditionalInfo = hanaInfoJSONMerge(raw.AdditionalInfo, [][2]string{{"hana_component", rec.at(23)}, {"hana_old_value", rec.at(26)}, {"hana_new_value", rec.at(27)}})
		if stmt == "" && par != "" {
			stmt = "ALTER SYSTEM ALTER CONFIGURATION ('" + rec.at(23) + "', 'SYSTEM') SET ('" + sec + "', '" + par + "') = '" + rec.at(27) + "'"
		}
		raw.RequestType = "DB_SQL"
	case strings.Contains(action, "AUDIT POLICY") || strings.Contains(action, "AUDIT CONFIGURATION") || strings.Contains(action, "AUDIT LOG") || strings.Contains(action, "AUDIT TRAIL"):
		raw.RequestType, raw.QueryCategory = "DB_SQL", "ADMIN"
	case isUserRole && !isDDL(action) || strings.HasPrefix(action, "CREATE USER") || strings.HasPrefix(action, "ALTER USER") || strings.HasPrefix(action, "DROP USER") ||
		strings.HasPrefix(action, "CREATE ROLE") || strings.HasPrefix(action, "DROP ROLE"):
		raw.RequestType, raw.QueryCategory = "DB_SQL", "DCL"
	case action == "DISCONNECT SESSION": // ALTER SYSTEM DISCONNECT SESSION '<id>' (an administrator ends a session); HANA writes no record for a normal exit
		raw.RequestType, raw.QueryCategory = "DB_SQL", "ADMIN"
	case isDDL(action):
		raw.RequestType, raw.QueryCategory = "DB_SQL", "DDL"
		// CREATE/DROP USER writes two records in HANA: the DCL (CREATE/DROP USER) and a side-effect schema record (CREATE/DROP SCHEMA, same statement text).
		// The records stay as HANA wrote them; but the schema record must not carry "user command" as its statement (so the privilege-change alarm is not counted twice):
		// the query text is in fact the audited action (DROP SCHEMA <name>), the original statement stays in additional info.
		if (action == "CREATE SCHEMA" || action == "DROP SCHEMA") && rec.at(16) != "" {
			if u := strings.ToUpper(stmt); strings.HasPrefix(u, "CREATE USER") || strings.HasPrefix(u, "DROP USER") {
				raw.AdditionalInfo = hanaInfoJSONMerge(raw.AdditionalInfo, [][2]string{{"hana_statement", stmt}})
				stmt = action + " " + rec.at(16)
			}
		}
	default: // SELECT, INSERT, UPDATE, DELETE, UPSERT, EXECUTE, CALL ...: the category derives from the statement (ParseQuery)
		raw.RequestType = "DB_SQL"
		if stmt == "" {
			raw.RequestType = "DB_ACCESS"
			raw.QueryCategory = map[string]string{"SELECT": "DQL_SELECT", "INSERT": "DML_MODIFY", "UPDATE": "DML_MODIFY", "DELETE": "DML_MODIFY", "UPSERT": "DML_MODIFY", "EXECUTE": "EXEC", "CALL": "EXEC"}[action]
		}
	}
	if raw.RequestType == "DB_SQL" || raw.RequestType == "DB_ACCESS" {
		raw.SqlQuery = stmt
		if stmt != "" && raw.Verb == action {
			if v := sqlFirstWordUpper(stmt); v != "" && (action == "SELECT" || action == "INSERT" || action == "UPDATE" || action == "DELETE") {
				raw.Verb = v
			}
		}
	}
	return raw, pgServerEvent
}

func hanaInfoJSONMerge(base string, kv [][2]string) string {
	m := map[string]string{}
	if base != "" {
		_ = json.Unmarshal([]byte(base), &m)
	}
	for _, p := range kv {
		if p[1] != "" {
			m[p[0]] = p[1]
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// parseHanaSyslog: is a syslog line that Vector could not recognise with any rule a HANA audit record? If the timestamp has no zone, the offset of the RFC 5424 header
// is used (RFC 3164 has no zone: treated as UTC). The line is NEVER stamped with the process's own time.
func parseHanaSyslog(payload, peer string) (RawLog, pgServerKind) {
	host, msg, hdrTS := "", payload, ""
	if m := hanaSyslogH.FindStringSubmatch(payload); m != nil {
		hdrTS, host, msg = m[1], nilHost(m[2]), m[3]
	} else if m := hanaSyslog3.FindStringSubmatch(payload); m != nil {
		hdrTS, host, msg = m[1], nilHost(m[2]), m[3]
	} else if strings.HasPrefix(payload, "<") {
		return RawLog{}, pgServerUnknown
	}
	var loc *time.Location
	if t, err := time.Parse(time.RFC3339Nano, hdrTS); err == nil {
		loc = t.Location() // the header's offset (including Z / +00:00) is a known zone; if there is no header nil (unknown)
		if _, off := t.Zone(); off == 0 {
			loc = time.UTC
		}
	}
	raw, kind := parseSelfManagedHanaLine(rsyslogUnescaper.Replace(msg), loc)
	if kind != pgServerEvent {
		return RawLog{}, kind
	}
	raw.ServerHostname = firstNonEmpty(raw.ServerHostname, host, peer)
	raw.RawPayload = payload
	raw.LogSource = "syslog"
	if peer != "" {
		raw.LogSource = "syslog:" + peer
	}
	return raw, kind
}

// ---------------------------------------------------------------------------------------------------------------------------
// Export job (Filebeat JSON): tools/audit-export/hana/qs-hana-audit-export.sh, a SYS.AUDIT_LOG row, with HANA's own column names.
// Recognition is by keys (TIMESTAMP, EVENT_ACTION, EVENT_STATUS, EVENT_LEVEL, AUDIT_POLICY_NAME + the job's own QS_ROW_ORDINAL).

func looksLikeHanaExport(sniff map[string]json.RawMessage) bool {
	for _, k := range []string{"TIMESTAMP", "EVENT_ACTION", "EVENT_STATUS", "EVENT_LEVEL", "AUDIT_POLICY_NAME", "QS_ROW_ORDINAL"} {
		if _, ok := sniff[k]; !ok {
			return false
		}
	}
	for _, k := range []string{"atype", "real_userid", "category", "action_id", "ACTION_NAME", "event_time_microseconds"} {
		if _, ok := sniff[k]; ok {
			return false
		}
	}
	return true
}

// parseHanaExportRow: the export job's JSON row -> event. host: Filebeat host.name (the server name if the row has no HOST).
func parseHanaExportRow(line, host string) (RawLog, bool) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var o map[string]any
	if err := dec.Decode(&o); err != nil || dec.More() {
		return RawLog{}, false
	}
	str := func(k string) string {
		switch v := o[k].(type) {
		case string:
			return v
		case json.Number:
			return v.String()
		}
		return ""
	}
	if !looksLikeHanaExportMap(o) {
		return RawLog{}, false
	}
	ord := str("QS_ROW_ORDINAL")
	if !hanaDigits.MatchString(ord) {
		return RawLog{}, false
	}
	g := make([]string, 38)
	set := func(n int, key string) { g[n-1] = str(key) }
	set(2, "SERVICE_NAME")
	set(3, "HOST")
	set(4, "QS_SYSTEM_ID")
	set(6, "PORT")
	set(7, "QS_DATABASE_NAME")
	set(8, "CLIENT_IP")
	set(9, "CLIENT_HOST")
	set(10, "CLIENT_PID")
	set(11, "CLIENT_PORT")
	set(12, "AUDIT_POLICY_NAME")
	set(13, "EVENT_LEVEL")
	set(14, "EVENT_ACTION")
	set(15, "USER_NAME")
	set(16, "SCHEMA_NAME")
	set(17, "OBJECT_NAME")
	set(18, "PRIVILEGE_NAME")
	set(19, "GRANTABLE")
	set(20, "ROLE_NAME")
	set(21, "GRANTEE")
	set(22, "EVENT_STATUS")
	set(23, "FILE_NAME")
	set(24, "SECTION")
	set(25, "KEY")
	set(26, "PREV_VALUE")
	set(27, "VALUE")
	set(28, "COMMENT")
	set(29, "STATEMENT_STRING")
	set(30, "CONNECTION_ID")
	set(31, "APPLICATION_USER_NAME")
	set(32, "ROLE_SCHEMA_NAME")
	set(33, "GRANTEE_SCHEMA_NAME")
	set(34, "ORIGIN_DATABASE_NAME")
	set(35, "ORIGIN_USER_NAME")
	set(36, "XS_APPLICATION_USER_NAME")
	set(37, "APPLICATION_NAME")
	set(38, "STATEMENT_USER_NAME")
	g[4] = "0" // the instance no is not in SYS.AUDIT_LOG: the common validation wants a number, the placeholder is not carried into the event (dropped below)
	if g[2] == "" {
		g[2] = host
	}
	var loc *time.Location
	if off := str("QS_UTC_OFFSET_SECONDS"); off != "" {
		if n, err := strconv.Atoi(off); err == nil && n > -86400 && n < 86400 {
			loc = time.FixedZone("hana", n)
			if n == 0 {
				loc = time.UTC
			}
		}
	}
	raw, kind := hanaFinish(hanaRec{f: g}, str("TIMESTAMP"), loc, false, "")
	if kind != pgServerEvent {
		return RawLog{}, false
	}
	raw.AdditionalInfo = hanaDropKey(raw.AdditionalInfo, "hana_instance")
	raw.AdditionalInfo = hanaInfoJSONMerge(raw.AdditionalInfo, [][2]string{{"hana_trail", "CSTABLE"}})
	raw.ServerHostname = firstNonEmpty(str("HOST"), host)
	raw.SequenceOrOffset = stableRowID("hana", raw.ServerHostname, str("PORT"), str("TIMESTAMP"), ord)
	raw.RawPayload = line
	return raw, true
}

func looksLikeHanaExportMap(o map[string]any) bool {
	for _, k := range []string{"TIMESTAMP", "EVENT_ACTION", "EVENT_STATUS", "EVENT_LEVEL", "AUDIT_POLICY_NAME", "QS_ROW_ORDINAL"} {
		if _, ok := o[k]; !ok {
			return false
		}
	}
	return true
}

func hanaDropKey(info, key string) string {
	m := map[string]string{}
	if info == "" || json.Unmarshal([]byte(info), &m) != nil {
		return info
	}
	delete(m, key)
	if len(m) == 0 {
		return ""
	}
	b, _ := json.Marshal(m)
	return string(b)
}

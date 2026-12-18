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
	"time"
)

// MySQL family running on its own server (MariaDB, Percona Server, MySQL Enterprise): the audit record arrives via syslog (5140/6514) or Filebeat->Kafka.
// Recognised formats (all were produced and tested on a real engine; docs/testing/2.0.114/mysql-self-managed.md):
//   1. MariaDB server_audit (file):  "YYYYMMDD hh:mm:ss,<host>,<user>,<client>,<connid>,<queryid>,<op>,<db>,<object>,<retcode>" (server local time, no zone).
//   2. MariaDB server_audit (output_type=syslog): NO time in the message ("<host>,<user>,..."); the event time is the time in the syslog header (RFC 5424: with zone).
//   3. Percona audit_log plugin, JSON format (file or SYSLOG handler): {"audit_record":{"name":"Query",...}} - time is UTC ("...Z").
//   4. audit_log_filter component (Percona 8.4 / MySQL Enterprise Audit), JSON format: indented records inside an array; "timestamp" is server local time (no zone),
//      if audit_log_filter.format_unix_timestamp=ON an extra "time" (UTC microseconds) arrives and is used.
// Format recognition is strict: lines of other engines (PostgreSQL, MongoDB, Couchbase, Guardium LEEF/JSON) do not enter here; a line that is not recognised or cannot be
// parsed safely goes to Unrecognised logs as before. A time without a zone: the zone is taken from the transport layer (RFC 5424 header, Filebeat event.timezone);
// if absent UTC is assumed and the event is marked "qs_time_assumed_utc". No time is ever derived from the delivery time (except MariaDB syslog:
// since the record has no time, the only time source is the sending rsyslog's stamp).

// mysqlNow: to pin the year inference in the RFC 3164 header in tests.
var mysqlNow = time.Now

const mysqlTSLayout = "2006-01-02 15:04:05.000"

var (
	mariaFileHead   = regexp.MustCompile(`^\d{8} \d{2}:\d{2}:\d{2},`)
	mariaSyslogHead = regexp.MustCompile(`^([^,\s]+),([^,]*),([^,]*),(\d+),(\d+),([A-Z_]+),`)
	mariaKnownOps   = map[string]bool{
		"CONNECT": true, "FAILED_CONNECT": true, "DISCONNECT": true, "QUERY": true, "READ": true, "WRITE": true, "CREATE": true,
		"ALTER": true, "DROP": true, "RENAME": true, "QUERY_DDL": true, "QUERY_DML": true, "QUERY_DCL": true, "QUERY_DML_NO_SELECT": true,
		"CHANGEUSER": true, "PROXY_CONNECT": true,
	}
	// Of the table access rows only the implicit internal tables in the "mysql" schema (side writes of GRANT/CREATE USER, statistics tables) are not events:
	// the statement itself is already in the QUERY row. Reads of mysql.user, performance_schema etc. stay events.
	mysqlInternalTables = map[string]bool{
		"table_stats": true, "column_stats": true, "index_stats": true, "db": true, "tables_priv": true, "columns_priv": true, "procs_priv": true,
		"proxies_priv": true, "roles_mapping": true, "global_priv": true, "proc": true, "event": true, "time_zone": true, "time_zone_name": true,
		"time_zone_transition": true, "time_zone_transition_type": true, "help_topic": true, "help_category": true, "help_keyword": true, "help_relation": true,
		"default_roles": true, "role_edges": true, "password_history": true, "component": true,
	}
	mysqlSyslog5424 = regexp.MustCompile(`(?s)^<\d{1,3}>[1-9]\d? (\S+) (\S+) (\S+) \S+ \S+ (?:-|(?:\[[^\]]*\])+) ?(.*)$`)
	mysqlSyslog3164 = regexp.MustCompile(`(?s)^<\d{1,3}>([A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d|\d{4}-\d\d-\d\dT\S+) (\S+) (?:([^\s:\[\]]+)(?:\[\d+\])?: ?)?(.*)$`)
	perconaUserRe   = regexp.MustCompile(`^(.*)\[([^\[\]]*)\] @ ([^\[\]]*)\[([^\[\]]*)\]$`)
)

// mysqlErrors: the most common error codes (the source writes only the number); an unknown code becomes "MySQL error N".
var mysqlErrors = map[int]string{
	1044: "Access denied for user to database", 1045: "Access denied for user (using password)", 1049: "Unknown database", 1050: "Table already exists",
	1051: "Unknown table", 1054: "Unknown column", 1062: "Duplicate entry", 1064: "You have an error in your SQL syntax", 1142: "Command denied to user for table",
	1143: "Command denied to user for column", 1146: "Table doesn't exist", 1227: "Access denied; you need the required privilege", 1396: "Operation failed (user)",
	1317: "Query execution was interrupted", 1205: "Lock wait timeout exceeded", 1213: "Deadlock found when trying to get lock",
}

// mysqlAuditErrorText: first the description in this table (including statement errors), otherwise the short table of the Aurora path (das.go), otherwise "MySQL error N".
func mysqlAuditErrorText(code string) string {
	code = strings.TrimSpace(code)
	if n, err := strconv.Atoi(code); err == nil {
		if t, ok := mysqlErrors[n]; ok {
			return fmt.Sprintf("%d: %s", n, t)
		}
	}
	return mysqlErrorText(code)
}

// flexStr: fields in JSON that are sometimes a number and sometimes text (connection_id, status).
type flexStr string

func (f *flexStr) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		*f = ""
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*f = flexStr(v)
		return nil
	}
	*f = flexStr(s)
	return nil
}

// mysqlAddInfo: additional_info JSON'una anahtar ekler (mevcut anahtarlar korunur).
func mysqlAddInfo(raw *RawLog, key, val string) {
	m := map[string]string{}
	if raw.AdditionalInfo != "" {
		_ = json.Unmarshal([]byte(raw.AdditionalInfo), &m)
	}
	m[key] = val
	b, _ := json.Marshal(m)
	raw.AdditionalInfo = string(b)
}

func mysqlFinish(raw *RawLog, vendor, product string) {
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "MYSQL", vendor, product, "mysql"
	raw.awsRDSNative = false
	raw.IsParsed = true
}

// mysqlWall: resolves a zoneless wall-clock time in loc (loc nil -> UTC, assumed=true). Returns UTC-format text.
func mysqlWall(layout, s string, loc *time.Location) (out string, assumed bool, ok bool) {
	assumed = loc == nil
	if loc == nil {
		loc = time.UTC
	}
	t, err := time.ParseInLocation(layout, s, loc)
	if err != nil {
		return "", false, false
	}
	return t.UTC().Format(mysqlTSLayout), assumed, true
}

// mysqlLocFromTZ: Filebeat event.timezone ("+03:00", "-0500", "UTC", "Europe/Istanbul") -> location; nil if it cannot be resolved.
func mysqlLocFromTZ(tz string) *time.Location {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return nil
	}
	if m := regexp.MustCompile(`^([+-])(\d{2}):?(\d{2})$`).FindStringSubmatch(tz); m != nil {
		h, _ := strconv.Atoi(m[2])
		mi, _ := strconv.Atoi(m[3])
		off := h*3600 + mi*60
		if m[1] == "-" {
			off = -off
		}
		return time.FixedZone(tz, off)
	}
	if tz == "Z" || strings.EqualFold(tz, "UTC") {
		return time.UTC
	}
	if l, err := time.LoadLocation(tz); err == nil {
		return l
	}
	return nil
}

// ---------------------------------------------------------------- MariaDB server_audit

// parseMariaSelfManaged: server_audit file line (the time is interpreted in loc) or syslog message. If hdrUTC is set (syslog output: no time in the message)
// it is used as the time; hdrAssumed says the header time had no zone.
func parseMariaSelfManaged(line string, loc *time.Location, hdrUTC time.Time, hdrAssumed bool) (RawLog, pgServerKind) {
	line = strings.TrimRight(line, "\r\n")
	assumed := false
	switch {
	case mariaFileHead.MatchString(line):
		// the time is inside the message
	case !hdrUTC.IsZero() && mariaSyslogHead.MatchString(line):
		line = hdrUTC.Format("20060102 15:04:05") + "," + line
		loc, assumed = time.UTC, hdrAssumed
	default:
		return RawLog{}, pgServerUnknown
	}
	// op must be from the known set (false match: some other comma-separated text)
	parts := strings.SplitN(line, ",", 9)
	if len(parts) < 9 || !mariaKnownOps[strings.ToUpper(parts[6])] {
		return RawLog{}, pgServerUnknown
	}
	truncated := false
	raw, ok := parseMariaDBAuditLine(line)
	if !ok {
		// The transport cut the line inside the statement (rsyslog maxMessageSize 8 KiB): since the user/client come BEFORE the statement the event is usable.
		cut, okc := mariaCloseTruncated(line, parts)
		if !okc {
			return RawLog{}, pgServerUnknown
		}
		raw, ok = parseMariaDBAuditLine(cut)
		if !ok {
			return RawLog{}, pgServerUnknown
		}
		raw.Succeeded, raw.Error, truncated = "", "", true
	}
	ts, as, okT := mysqlWall(mysqlTSLayout, raw.SqlTimestamp, loc)
	if !okT {
		return RawLog{}, pgServerUnknown
	}
	raw.SqlTimestamp = ts
	assumed = assumed || as
	if raw.Error != "" && strings.HasPrefix(raw.Error, "retcode ") {
		raw.Error = mysqlAuditErrorText(strings.TrimPrefix(raw.Error, "retcode "))
	}
	// Implicit internal table accesses are not events.
	if raw.RequestType == "DB_ACCESS" && len(raw.AffectedTables) == 1 && strings.EqualFold(raw.DbName, "mysql") && mysqlInternalTables[strings.ToLower(raw.AffectedTables[0])] {
		return RawLog{}, pgServerSkip
	}
	mysqlFinish(&raw, "MariaDB", "MariaDB (server_audit)")
	if assumed {
		mysqlAddInfo(&raw, "qs_time_assumed_utc", "true")
	}
	if truncated {
		mysqlAddInfo(&raw, "qs_statement_truncated", "true")
	}
	raw.RawPayload = line
	return raw, pgServerEvent
}

// mariaCloseTruncated: closes the unclosed quoted statement of a truncated QUERY line; only for lines that really look truncated (long, statement started, no closing
// quote).
func mariaCloseTruncated(line string, parts []string) (string, bool) {
	if len(line) < 1024 || strings.ToUpper(parts[6]) != "QUERY" || !strings.HasPrefix(parts[8], "'") {
		return "", false
	}
	rest := parts[8]
	for i := 1; i < len(rest); i++ {
		if rest[i] == '\\' {
			i++
			continue
		}
		if rest[i] == '\'' {
			return "", false // closed: not truncated, another problem
		}
	}
	n := 0
	for i := len(line) - 1; i >= 0 && line[i] == '\\'; i-- {
		n++
	}
	if n%2 == 1 {
		line = line[:len(line)-1]
	}
	return line + "'", true
}

// ---------------------------------------------------------------- Percona audit_log (JSON)

type perconaRec struct {
	Name         string  `json:"name"`
	Timestamp    string  `json:"timestamp"`
	CommandClass string  `json:"command_class"`
	ConnectionID flexStr `json:"connection_id"`
	Status       flexStr `json:"status"`
	SQLText      string  `json:"sqltext"`
	User         string  `json:"user"`
	OSUser       string  `json:"os_user"`
	OSLogin      string  `json:"os_login"`
	Host         string  `json:"host"`
	IP           string  `json:"ip"`
	DB           string  `json:"db"`
}

func parsePerconaJSONRecord(line string) (RawLog, pgServerKind) {
	var env struct {
		R *perconaRec `json:"audit_record"`
	}
	if err := json.Unmarshal([]byte(line), &env); err != nil || env.R == nil || env.R.Name == "" || env.R.Timestamp == "" {
		return RawLog{}, pgServerUnknown
	}
	r := env.R
	switch r.Name {
	case "Ping":
		return RawLog{RuleDescription: hbMarker}, pgServerSkip // health probe (mysqladmin ping): not an event; the server's heartbeat (mysql_heartbeat)
	case "Audit", "NoAudit", "Shutdown":
		return RawLog{}, pgServerSkip // server startup/shutdown record: not an event
	case "Connect", "Quit", "Query", "Execute", "Prepare", "Init DB", "Change user", "Create DB", "Drop DB":
	default:
		return RawLog{}, pgServerUnknown
	}
	t, err := time.Parse(time.RFC3339, r.Timestamp)
	if err != nil {
		return RawLog{}, pgServerUnknown
	}
	raw := RawLog{
		SqlTimestamp: t.UTC().Format(mysqlTSLayout), SessionId: string(r.ConnectionID), DbName: r.DB, OsUser: firstNonEmpty(r.OSUser, r.OSLogin),
		RuleDescription: r.Name, ClientIp: r.IP, ClientHostname: r.Host, RawPayload: line,
	}
	user := r.User
	if m := perconaUserRe.FindStringSubmatch(user); m != nil { // "alice[alice] @ host [10.0.0.1]"
		user = m[1]
	}
	raw.DbUser = user
	status := strings.TrimSpace(string(r.Status))
	failed := status != "" && status != "0"
	switch r.Name {
	case "Connect":
		raw.RequestType, raw.QueryCategory, raw.Verb, raw.Succeeded = "SESSION_CONNECT", "AUTH", "CONNECT", "TRUE"
		if failed {
			raw.Verb, raw.Succeeded, raw.Error = "FAILED_CONNECT", "FALSE", mysqlAuditErrorText(status)
		}
	case "Quit":
		raw.RequestType, raw.QueryCategory, raw.Verb = "SESSION_DISCONNECT", "AUTH", "DISCONNECT"
	case "Change user":
		raw.RequestType, raw.QueryCategory, raw.Verb, raw.Succeeded = "SESSION_CONNECT", "AUTH", "CHANGE_USER", "TRUE"
		if failed {
			raw.Succeeded, raw.Error = "FALSE", mysqlAuditErrorText(status)
		}
	default:
		if strings.TrimSpace(r.SQLText) == "" {
			return RawLog{}, pgServerUnknown
		}
		raw.RequestType, raw.SqlQuery = "DB_SQL", r.SQLText
		raw.Verb = sqlFirstWordUpper(r.SQLText)
		raw.Succeeded = "TRUE"
		if failed {
			raw.Succeeded, raw.Error = "FALSE", mysqlAuditErrorText(status)
		}
	}
	mysqlFinish(&raw, "Percona", "Percona Server (audit_log)")
	return raw, pgServerEvent
}

// ---------------------------------------------------------------- audit_log_filter component (JSON)

type mysqlFilterRec struct {
	Timestamp    string      `json:"timestamp"`
	Time         json.Number `json:"time"`
	Class        string      `json:"class"`
	Event        string      `json:"event"`
	ConnectionID flexStr     `json:"connection_id"`
	Account      struct {
		User string `json:"user"`
		Host string `json:"host"`
	} `json:"account"`
	Login struct {
		User string `json:"user"`
		OS   string `json:"os"`
		IP   string `json:"ip"`
	} `json:"login"`
	ConnectionData *struct {
		ConnectionType string         `json:"connection_type"`
		Status         flexStr        `json:"status"`
		DB             string         `json:"db"`
		Attributes     map[string]any `json:"connection_attributes"`
	} `json:"connection_data"`
	GeneralData *struct {
		Command    string  `json:"command"`
		SQLCommand string  `json:"sql_command"`
		Query      string  `json:"query"`
		Status     flexStr `json:"status"`
	} `json:"general_data"`
	TableAccessData *struct {
		DB         string `json:"db"`
		Table      string `json:"table"`
		Query      string `json:"query"`
		SQLCommand string `json:"sql_command"`
	} `json:"table_access_data"`
}

// mysqlTrimFilterRecord: drops the leftover "[" at the start / "," and "]" at the end of the record in the Filebeat multi-line join.
func mysqlTrimFilterRecord(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "]")
	s = strings.TrimSpace(s)
	return strings.TrimSuffix(s, ",")
}

func parseMySQLFilterRecord(text string, loc *time.Location) (RawLog, pgServerKind) {
	text = mysqlTrimFilterRecord(text)
	if !strings.HasPrefix(text, "{") || !strings.Contains(text, `"class"`) || !strings.Contains(text, `"event"`) {
		return RawLog{}, pgServerUnknown
	}
	var r mysqlFilterRec
	if err := json.Unmarshal([]byte(text), &r); err != nil || r.Class == "" || r.Event == "" || (r.Timestamp == "" && r.Time == "") {
		return RawLog{}, pgServerUnknown
	}
	switch {
	case r.Class == "audit" && (r.Event == "startup" || r.Event == "shutdown"):
		return RawLog{}, pgServerSkip
	case r.Class == "connection" && (r.Event == "connect" || r.Event == "disconnect" || r.Event == "change_user") && r.ConnectionData != nil:
	case r.Class == "general" && r.Event == "status" && r.GeneralData != nil:
	case r.Class == "general" && r.GeneralData != nil && (r.Event == "log" || r.Event == "result" || r.Event == "error"):
		return RawLog{}, pgServerSkip // an intermediate stage of the same statement: the single event is "status"
	case r.Class == "table_access" && r.TableAccessData != nil && r.TableAccessData.Table != "":
	default:
		return RawLog{}, pgServerUnknown
	}
	raw := RawLog{SessionId: string(r.ConnectionID), DbUser: firstNonEmpty(r.Account.User, r.Login.User), ClientIp: r.Login.IP, ClientHostname: r.Account.Host,
		OsUser: r.Login.OS, RuleDescription: r.Class + "/" + r.Event, RawPayload: text}
	assumed := false
	if us, err := r.Time.Int64(); err == nil && r.Time != "" {
		raw.SqlTimestamp = time.UnixMicro(us).UTC().Format(mysqlTSLayout)
	} else {
		ts, as, ok := mysqlWall("2006-01-02 15:04:05", r.Timestamp, loc)
		if !ok {
			return RawLog{}, pgServerUnknown
		}
		raw.SqlTimestamp, assumed = ts, as
	}
	switch r.Class {
	case "connection":
		cd := r.ConnectionData
		raw.DbName, raw.NetworkProtocol = cd.DB, cd.ConnectionType
		raw.QueryCategory = "AUTH"
		switch r.Event {
		case "connect", "change_user":
			raw.RequestType, raw.Verb, raw.Succeeded = "SESSION_CONNECT", "CONNECT", "TRUE"
			if r.Event == "change_user" {
				raw.Verb = "CHANGE_USER"
			}
			if st := strings.TrimSpace(string(cd.Status)); st != "" && st != "0" {
				raw.Verb, raw.Succeeded, raw.Error = "FAILED_CONNECT", "FALSE", mysqlAuditErrorText(st)
			}
		case "disconnect":
			raw.RequestType, raw.Verb = "SESSION_DISCONNECT", "DISCONNECT"
		}
	case "general":
		g := r.GeneralData
		if strings.TrimSpace(g.Query) == "" {
			if strings.EqualFold(strings.TrimSpace(g.Command), "Ping") {
				return RawLog{RuleDescription: hbMarker}, pgServerSkip // health probe: the server's heartbeat
			}
			return RawLog{}, pgServerSkip
		}
		raw.RequestType, raw.SqlQuery, raw.Succeeded = "DB_SQL", g.Query, "TRUE"
		raw.Verb = firstNonEmpty(sqlFirstWordUpper(g.Query), strings.ToUpper(g.SQLCommand))
		if st := strings.TrimSpace(string(g.Status)); st != "" && st != "0" {
			raw.Succeeded, raw.Error = "FALSE", mysqlAuditErrorText(st)
		}
	case "table_access":
		t := r.TableAccessData
		raw.RequestType, raw.DbName, raw.Objects, raw.Succeeded = "DB_ACCESS", t.DB, t.DB+"."+t.Table, "TRUE"
		raw.AffectedTables = []string{t.Table}
		raw.Verb = strings.ToUpper(r.Event)
		raw.QueryCategory = "DML_MODIFY"
		if r.Event == "read" {
			raw.QueryCategory = "DQL_SELECT"
		}
		if strings.EqualFold(t.DB, "mysql") && mysqlInternalTables[strings.ToLower(t.Table)] {
			return RawLog{}, pgServerSkip
		}
	}
	mysqlFinish(&raw, "MySQL", "MySQL Enterprise Audit / Percona audit_log_filter")
	if assumed {
		mysqlAddInfo(&raw, "qs_time_assumed_utc", "true")
	}
	return raw, pgServerEvent
}

// ---------------------------------------------------------------- common entry points

// parseMySQLSelfManagedLine: a single record with the transport header stripped (Filebeat message or syslog message). The strictest formats are tried first.
func parseMySQLSelfManagedLine(line string, loc *time.Location) (RawLog, pgServerKind) {
	t := strings.TrimSpace(line)
	switch {
	case t == "" || t == "[" || t == "]" || t == ",":
		if t == "" {
			return RawLog{}, pgServerUnknown
		}
		return RawLog{}, pgServerSkip // the bracket lines of the audit_log_filter array
	case strings.HasPrefix(t, `{"audit_record":`):
		return parsePerconaJSONRecord(t)
	case strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") || strings.HasSuffix(t, "]") || strings.HasSuffix(t, "},"):
		return parseMySQLFilterRecord(t, loc)
	case mariaFileHead.MatchString(t):
		return parseMariaSelfManaged(t, loc, time.Time{}, false)
	}
	return RawLog{}, pgServerUnknown
}

// splitMySQLSyslog: separates the sender name, program tag, header time (UTC) and message from a syslog line. tz: the location if the header has a zone; assumed:
// the time has no zone (RFC 3164).
func splitMySQLSyslog(payload string) (host, app, msg string, ts time.Time, loc *time.Location, assumed, ok bool) {
	if m := mysqlSyslog5424.FindStringSubmatch(payload); m != nil {
		if t, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
			return nilHost(m[2]), m[3], m[4], t.UTC(), t.Location(), false, true
		}
		return "", "", "", time.Time{}, nil, false, false
	}
	if m := mysqlSyslog3164.FindStringSubmatch(payload); m != nil {
		host, app, msg = nilHost(m[2]), m[3], m[4]
		if t, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
			return host, app, msg, t.UTC(), t.Location(), false, true
		}
		now := mysqlNow().UTC()
		t, err := time.Parse("2006 Jan _2 15:04:05", fmt.Sprintf("%d %s", now.Year(), m[1]))
		if err != nil {
			return "", "", "", time.Time{}, nil, false, false
		}
		if t.After(now.Add(36 * time.Hour)) {
			t = t.AddDate(-1, 0, 0)
		}
		return host, app, msg, t, nil, true, true
	}
	return "", "", "", time.Time{}, nil, false, false
}

// parseMySQLSyslog: is a syslog line that Vector did not recognise an audit record of the MySQL family on its own server? peer: the remote end of the connection.
func parseMySQLSyslog(payload, peer string) (RawLog, pgServerKind) {
	host, _, msg, ts, loc, assumed, ok := splitMySQLSyslog(payload)
	if !ok {
		// A raw record without a header (formats that carry their own time)
		raw, kind := parseMySQLSelfManagedLine(rsyslogUnescaper.Replace(payload), nil)
		return mysqlSyslogFinish(raw, kind, "", payload, peer)
	}
	// The audit_log_filter array brackets exist only in the file (Filebeat); in syslog a lone "[" / "]" / "," is another source's line: it is not silently
	// dropped, it stays visible as unrecognised (distribution safety test).
	if t := strings.TrimSpace(msg); t == "[" || t == "]" || t == "," {
		return RawLog{}, pgServerUnknown
	}
	msg = strings.TrimSpace(msg)
	var raw RawLog
	kind := pgServerUnknown
	if mariaSyslogHead.MatchString(msg) && mariaKnownOps[mariaSyslogHead.FindStringSubmatch(msg)[6]] {
		raw, kind = parseMariaSelfManaged(msg, nil, ts, assumed)
	} else {
		raw, kind = parseMySQLSelfManagedLine(rsyslogUnescaper.Replace(msg), loc)
	}
	return mysqlSyslogFinish(raw, kind, host, payload, peer)
}

func mysqlSyslogFinish(raw RawLog, kind pgServerKind, host, payload, peer string) (RawLog, pgServerKind) {
	if kind != pgServerEvent {
		if kind == pgServerSkip { // the dropped record carries the server identity and the heartbeat marker (auditheartbeat.go)
			return RawLog{ServerHostname: firstNonEmpty(host, peer), RuleDescription: raw.RuleDescription}, kind
		}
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

// mysqlFilebeatEvent: is the Filebeat message an audit record of the MySQL family? The event arrives with its server name, source and identity filled in. The identity is derived from the full
// text of the record (the same statement in the same second stays separate events; redelivery of the same record is one event).
func mysqlFilebeatEvent(env filebeatEnvelope, inner string, base RawLog, host string) (RawLog, pgServerKind) {
	if strings.Contains(inner, `"atype"`) || strings.Contains(inner, `"real_userid"`) {
		return RawLog{}, pgServerUnknown
	}
	var loc *time.Location
	if env.Event != nil {
		loc = mysqlLocFromTZ(env.Event.Timezone)
	}
	dropID := "mysql_server_log"
	my, kind := parseMySQLSelfManagedLine(inner, loc)
	if kind == pgServerUnknown {
		my, kind = parseClickHouseAuditRow(inner, loc) // ClickHouse export row (clickhouseselfmanaged.go)
		dropID = "clickhouse_server_log"
	}
	if kind == pgServerSkip {
		countDrop(DropKindBuiltin, hbDropID(my, dropID), 1) // not an event: not written, counted (the caller marks the row Ignored)
	}
	if kind != pgServerEvent {
		return RawLog{}, kind
	}
	my.ReceivedAt, my.SenderIp, my.LogSource, my.Source = base.ReceivedAt, base.SenderIp, base.LogSource, base.LogSource
	my.ServerHostname = firstNonEmpty(my.ServerHostname, host)
	my.RawPayload = env.Message
	my.AffectedTables = firstNonNilSlice(my.AffectedTables, base.AffectedTables)
	sum := sha256.Sum256([]byte(base.LogSource + "|" + inner))
	my.Signature = hex.EncodeToString(sum[:])
	return my, kind
}

func firstNonNilSlice(a, b []string) []string {
	if a != nil {
		return a
	}
	return b
}

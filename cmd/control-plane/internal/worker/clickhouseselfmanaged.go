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

// ClickHouse on its own server (as the audited database; QubeSight's own ClickHouse is not the subject): ClickHouse has no audit log,
// the audit trail is system.query_log (statements) and system.session_log (sessions). The tools/audit-export/clickhouse/ export job writes the new
// rows of these two tables, with the table's OWN column names, as one JSON per row to a local file, Filebeat ships it; the row type is recognized from the keys.
//   - query_log: one event = one statement. QueryFinish and Exception* rows are events; QueryStart is not written (the second row of the same statement, has no result/error).
//     A failed statement: Succeeded=FALSE, exception_code/exception as the error. The verb and objects come from the row's own fields (query_kind, tables):
//     ParseQuery has MySQL grammar and cannot parse ClickHouse syntax (ENGINE=..., FORMAT, ALTER...UPDATE); the category is taken from kind, the tables from the row.
//   - session_log: LoginSuccess/LoginFailure/Logout -> SESSION_CONNECT (failed login succeeded=FALSE) / SESSION_DISCONNECT.
//   - Noise (not written, counted as "clickhouse_server_log"): QueryStart, the export job's own queries (log_comment qs-audit-export...),
//     distributed subqueries (is_initial_query=0 or initial_query_id != query_id), the server's own AsyncInsertFlush rows (the actual INSERT row
//     already exists), the server's periodic monitoring queries (system.part_log / system.replicas summaries).
// Time: the export job writes event_time_microseconds as UTC epoch microseconds; if a zoneless text ("2026-11-26 21:25:23.123456") arrives the zone
// is taken from Filebeat event.timezone, otherwise UTC is assumed and the event is marked "qs_time_assumed_utc".

type chQueryRow struct {
	Hostname       string      `json:"hostname"`
	Type           string      `json:"type"`
	EventTime      json.Number `json:"event_time_microseconds"`
	QueryID        string      `json:"query_id"`
	InitialQueryID string      `json:"initial_query_id"`
	IsInitial      *flexStr    `json:"is_initial_query"`
	User           *string     `json:"user"`
	Address        string      `json:"address"`
	Port           flexStr     `json:"port"`
	CurrentDB      string      `json:"current_database"`
	Query          *string     `json:"query"`
	QueryKind      string      `json:"query_kind"`
	Tables         []string    `json:"tables"`
	ExceptionCode  flexStr     `json:"exception_code"`
	Exception      string      `json:"exception"`
	ReadRows       flexStr     `json:"read_rows"`
	WrittenRows    flexStr     `json:"written_rows"`
	ResultRows     flexStr     `json:"result_rows"`
	DurationMs     flexStr     `json:"query_duration_ms"`
	Interface      flexStr     `json:"interface"`
	ClientHost     string      `json:"client_hostname"`
	LogComment     string      `json:"log_comment"`
}

type chSessionRow struct {
	Hostname      string      `json:"hostname"`
	Type          string      `json:"type"`
	EventTime     json.Number `json:"event_time_microseconds"`
	AuthID        string      `json:"auth_id"`
	SessionID     string      `json:"session_id"`
	User          *string     `json:"user"`
	ClientAddress string      `json:"client_address"`
	ClientPort    flexStr     `json:"client_port"`
	Interface     flexStr     `json:"interface"`
	ClientHost    string      `json:"client_hostname"`
	FailureReason string      `json:"failure_reason"`
}

var chInterfaces = map[string]string{"1": "TCP", "2": "HTTP", "3": "gRPC", "4": "MySQL", "5": "PostgreSQL", "6": "Local", "7": "TCP_Interserver", "8": "Prometheus", "9": "Background", "10": "ArrowFlight"}

var chMutation = regexp.MustCompile(`(?is)^\s*alter\s+table\s+\S+(?:\s+on\s+cluster\s+\S+)?\s+(?:update|delete)\b`)

// chProbePrefixes: the ClickHouse server's own periodic monitoring queries (observed in a real sample; 127.0.0.1, user default).
var chProbePrefixes = []string{
	"SELECT toUInt8(event_type), sum(rows), count() FROM system.part_log",
	"SELECT 100, sum(queue_size), max(absolute_delay) FROM system.replicas",
}

var chKindCategory = map[string]string{
	"SELECT": "DQL_SELECT", "INSERT": "DML_MODIFY", "CREATE": "DDL", "DROP": "DDL", "ALTER": "DDL", "RENAME": "DDL", "TRUNCATE": "DDL", "OPTIMIZE": "DDL",
	"GRANT": "DCL", "REVOKE": "DCL", "SYSTEM": "ADMIN", "KILLQUERY": "ADMIN", "SHOW": "ADMIN", "DESCRIBE": "ADMIN", "EXPLAIN": "ADMIN", "EXISTS": "ADMIN",
	"CHECK": "ADMIN", "USE": "SESSION", "SET": "SESSION",
}

func chIP(a string) string {
	a = strings.TrimPrefix(strings.TrimSpace(a), "::ffff:")
	if a == "" || a == "::" || a == "0.0.0.0" {
		return ""
	}
	return a
}

func chUser(u *string) string {
	if u == nil {
		return ""
	}
	return *u
}

// chTime: event_time_microseconds number/text (epoch microseconds or zoneless date-time).
func chTime(n json.Number, loc *time.Location) (ts string, assumed, ok bool) {
	s := strings.TrimSpace(n.String())
	if s == "" {
		return "", false, false
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil && v > 1e14 {
		return time.UnixMicro(v).UTC().Format(mysqlTSLayout), false, true
	}
	return "", false, false
}

// chRawTime: decodes event_time_microseconds if it is text ("2026-11-26 21:25:23.123456"). Since json.Number rejects a text value that is not a number the text
// field is read separately.
func chTimeFromAny(raw map[string]json.RawMessage, key string, loc *time.Location) (ts string, assumed, ok bool) {
	v, has := raw[key]
	if !has {
		return "", false, false
	}
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		s = strings.TrimSpace(s)
		if allDigits(s) && len(s) >= 15 {
			us, _ := strconv.ParseInt(s, 10, 64)
			return time.UnixMicro(us).UTC().Format(mysqlTSLayout), false, true
		}
		for _, layout := range []string{"2006-01-02 15:04:05.999999", "2006-01-02 15:04:05"} {
			if t, a, k := mysqlWall(layout, s, loc); k {
				return t, a, true
			}
		}
		return "", false, false
	}
	var n json.Number
	if err := json.Unmarshal(v, &n); err == nil {
		return chTime(n, loc)
	}
	return "", false, false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// parseClickHouseAuditRow: a single JSON row of the export job (query_log or session_log).
func parseClickHouseAuditRow(text string, loc *time.Location) (RawLog, pgServerKind) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "{") || !strings.HasSuffix(text, "}") || !strings.Contains(text, `"event_time_microseconds"`) {
		return RawLog{}, pgServerUnknown
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &keys); err != nil {
		return RawLog{}, pgServerUnknown
	}
	_, hasQ := keys["query_id"]
	_, hasA := keys["auth_id"]
	switch {
	case hasQ && !hasA:
		return parseClickHouseQueryRow(text, keys, loc)
	case hasA && !hasQ:
		return parseClickHouseSessionRow(text, keys, loc)
	}
	return RawLog{}, pgServerUnknown
}

func chFinish(raw *RawLog, product string, assumed bool, text string) {
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "CLICKHOUSE", "ClickHouse", product, "clickhouse"
	raw.IsParsed = true
	raw.RawPayload = text
	if assumed {
		mysqlAddInfo(raw, "qs_time_assumed_utc", "true")
	}
}

func parseClickHouseQueryRow(text string, keys map[string]json.RawMessage, loc *time.Location) (RawLog, pgServerKind) {
	var r chQueryRow
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		// event_time_microseconds may be text: the number field gives an error; try again
		if !chUnmarshalWithoutTime(keys, &r) {
			return RawLog{}, pgServerUnknown
		}
	}
	switch r.Type {
	case "QueryStart":
		return RawLog{}, pgServerSkip
	case "QueryFinish", "ExceptionBeforeStart", "ExceptionWhileProcessing":
	default:
		return RawLog{}, pgServerUnknown
	}
	if r.Query == nil || r.User == nil || r.QueryID == "" {
		return RawLog{}, pgServerUnknown
	}
	ts, assumed, ok := chTimeFromAny(keys, "event_time_microseconds", loc)
	if !ok {
		return RawLog{}, pgServerUnknown
	}
	// noise
	q := *r.Query
	if strings.HasPrefix(r.LogComment, "qs-audit-export") || r.QueryKind == "AsyncInsertFlush" ||
		(r.IsInitial != nil && strings.TrimSpace(string(*r.IsInitial)) == "0") || (r.InitialQueryID != "" && r.InitialQueryID != r.QueryID) {
		return RawLog{}, pgServerSkip
	}
	for _, p := range chProbePrefixes {
		if strings.HasPrefix(q, p) {
			return RawLog{}, pgServerSkip
		}
	}
	raw := RawLog{
		SqlTimestamp: ts, DbUser: *r.User, DbName: r.CurrentDB, ClientIp: chIP(r.Address), ClientPort: strings.TrimSpace(string(r.Port)), ClientHostname: r.ClientHost,
		ServerHostname: r.Hostname, RequestType: "DB_SQL", SqlQuery: q, RuleDescription: r.Type, NetworkProtocol: chInterfaces[strings.TrimSpace(string(r.Interface))],
		ResponseTime: strings.TrimSpace(string(r.DurationMs)), ReturnedDataCount: strings.TrimSpace(string(r.ResultRows)), RecordsAffected: strings.TrimSpace(string(r.WrittenRows)),
	}
	if raw.ClientPort == "0" {
		raw.ClientPort = ""
	}
	kind := strings.ToUpper(r.QueryKind)
	raw.Verb = firstNonEmpty(kind, sqlFirstWordUpper(q))
	switch {
	case chMutation.MatchString(q):
		raw.QueryCategory = "DML_MODIFY" // ALTER TABLE ... UPDATE/DELETE is a change (mutation)
	case chKindCategory[kind] != "":
		raw.QueryCategory = chKindCategory[kind]
	default:
		raw.QueryCategory = keywordCategory(q)
	}
	// Objects from the row itself; system.one (a constant source like SELECT 1) is not an object when another table is present.
	var tables []string
	for _, t := range r.Tables {
		if t == "system.one" && len(r.Tables) > 1 {
			continue
		}
		tables = append(tables, t)
	}
	if len(tables) == 0 && kind != "SELECT" && kind != "" {
		tables = fallbackTables(q)
	}
	raw.AffectedTables = tables
	if raw.AffectedTables == nil {
		raw.AffectedTables = []string{}
	}
	raw.Objects = strings.Join(tables, ",")
	if r.Type == "QueryFinish" {
		raw.Succeeded = "TRUE"
	} else {
		raw.Succeeded = "FALSE"
		code := strings.TrimSpace(string(r.ExceptionCode))
		msg := strings.TrimSpace(r.Exception)
		if len(msg) > 1000 {
			msg = msg[:1000]
		}
		raw.Error = strings.TrimSpace(code + ": " + msg)
		if code == "" || code == "0" {
			raw.Error = msg
		}
	}
	raw.SequenceOrOffset = stableRowID("ch", r.Hostname, r.QueryID, r.Type, ts)
	chFinish(&raw, "ClickHouse (system.query_log)", assumed, text)
	return raw, pgServerEvent
}

func parseClickHouseSessionRow(text string, keys map[string]json.RawMessage, loc *time.Location) (RawLog, pgServerKind) {
	var r chSessionRow
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		if !chUnmarshalWithoutTime(keys, &r) {
			return RawLog{}, pgServerUnknown
		}
	}
	switch r.Type {
	case "LoginSuccess", "LoginFailure", "Logout":
	default:
		return RawLog{}, pgServerUnknown
	}
	ts, assumed, ok := chTimeFromAny(keys, "event_time_microseconds", loc)
	if !ok || r.AuthID == "" {
		return RawLog{}, pgServerUnknown
	}
	raw := RawLog{
		SqlTimestamp: ts, DbUser: chUser(r.User), SessionId: r.AuthID, ClientIp: chIP(r.ClientAddress), ClientPort: strings.TrimSpace(string(r.ClientPort)),
		ClientHostname: r.ClientHost, ServerHostname: r.Hostname, QueryCategory: "AUTH", RuleDescription: r.Type, NetworkProtocol: chIfaceName(string(r.Interface)),
	}
	if raw.ClientPort == "0" {
		raw.ClientPort = ""
	}
	switch r.Type {
	case "LoginSuccess":
		raw.RequestType, raw.Verb, raw.Succeeded = "SESSION_CONNECT", "CONNECT", "TRUE"
	case "LoginFailure":
		raw.RequestType, raw.Verb, raw.Succeeded = "SESSION_CONNECT", "FAILED_CONNECT", "FALSE"
		raw.Error = firstNonEmpty(strings.TrimSpace(r.FailureReason), "login failure")
	case "Logout":
		raw.RequestType, raw.Verb = "SESSION_DISCONNECT", "DISCONNECT"
	}
	raw.SequenceOrOffset = stableRowID("ch", r.Hostname, r.AuthID, r.SessionID, r.Type, ts)
	chFinish(&raw, "ClickHouse (system.session_log)", assumed, text)
	return raw, pgServerEvent
}

// chIfaceName: the interface is text ("TCP") in session_log, a number in query_log.
func chIfaceName(s string) string {
	s = strings.TrimSpace(s)
	if n, ok := chInterfaces[s]; ok {
		return n
	}
	return s
}

// chUnmarshalWithoutTime: if event_time_microseconds is text the field does not fit json.Number; it re-reads without time (the time is decoded separately in chTimeFromAny).
func chUnmarshalWithoutTime(keys map[string]json.RawMessage, v any) bool {
	cp := make(map[string]json.RawMessage, len(keys))
	for k, x := range keys {
		if k != "event_time_microseconds" {
			cp[k] = x
		}
	}
	b, _ := json.Marshal(cp)
	return json.Unmarshal(b, v) == nil
}

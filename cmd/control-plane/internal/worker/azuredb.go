// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Azure managed databases' diagnostic setting (Diagnostic Setting) -> Event Hub records. Azure SQL Database / Managed Instance / Synapse auditing
// (SQLSecurityAuditEvents) is in cloudaudit.go; here are the Azure Database for PostgreSQL and MySQL flexible server records and the product name from the resource ID.
//
// Sources (research of 10 November 2026; until verified on real Azure the field names are accepted in several spellings):
//   - PostgreSQL: category "PostgreSQLLogs", operationName "LogEvent", properties.message is the whole line (including the prefix; the default log_line_prefix
//     "%t-%c-": time + session ID, NO user/database/IP). pgaudit lines "AUDIT: SESSION|OBJECT,...".
//     https://learn.microsoft.com/azure/postgresql/flexible-server/concepts-logging
//   - MySQL: category "MySqlAuditLogs"; connection_log / general_log / table_access_log events. In Log Analytics the fields have _s/_d suffixes, in the resource-specific
//     table CamelCase (EventClass, SqlText); in Event Hub they are expected without a suffix. All three are accepted.
//     https://learn.microsoft.com/azure/mysql/flexible-server/concepts-audit-logs

// azureResourceKind derives the database type from the record's resourceId: postgres | mysql | sqlmi | synapse | sqldb | "".
func azureResourceKind(obj map[string]any) string {
	rid := strings.ToUpper(looseString(obj["resourceId"]))
	if rid == "" {
		rid = strings.ToUpper(looseString(obj["ResourceId"]))
	}
	switch {
	case strings.Contains(rid, "/MICROSOFT.DBFORPOSTGRESQL/"):
		return "postgres"
	case strings.Contains(rid, "/MICROSOFT.DBFORMYSQL/"):
		return "mysql"
	case strings.Contains(rid, "/MICROSOFT.SQL/MANAGEDINSTANCES/"):
		return "sqlmi"
	case strings.Contains(rid, "/MICROSOFT.SYNAPSE/"):
		return "synapse"
	case strings.Contains(rid, "/MICROSOFT.SQL/SERVERS/"):
		return "sqldb"
	case strings.Contains(rid, "/MICROSOFT.DOCUMENTDB/DATABASEACCOUNTS/"):
		return "cosmos"
	case strings.Contains(rid, "/MICROSOFT.DOCUMENTDB/MONGOCLUSTERS/"):
		return "cosmos-vcore"
	}
	return ""
}

// azureResourceName returns the server name in the resourceId (.../FLEXIBLESERVERS/<name>, .../SERVERS/<name>, .../MANAGEDINSTANCES/<name>, .../WORKSPACES/<name>);
// if absent LogicalServerName. Azure writes the ID in uppercase; the name is lowercased (Azure server names are lowercase).
func azureResourceName(obj map[string]any) string {
	rid := looseString(obj["resourceId"])
	if rid == "" {
		rid = looseString(obj["ResourceId"])
	}
	parts := strings.Split(rid, "/")
	for i := 0; i+1 < len(parts); i++ {
		switch strings.ToUpper(parts[i]) {
		case "FLEXIBLESERVERS", "SERVERS", "MANAGEDINSTANCES", "WORKSPACES", "DATABASEACCOUNTS", "MONGOCLUSTERS":
			return strings.ToLower(parts[i+1])
		}
	}
	return strings.ToLower(azureField(azureProps(obj), "LogicalServerName", "logicalServerName"))
}

// ---- Azure Database for PostgreSQL flexible server (PostgreSQLLogs) ----

func looksLikeAzurePostgresLog(obj map[string]any) bool {
	if strings.EqualFold(looseString(obj["category"]), "PostgreSQLLogs") {
		return true
	}
	return azureResourceKind(obj) == "postgres" && strings.EqualFold(looseString(obj["operationName"]), "LogEvent")
}

var (
	// The default prefix "%t-%c-": "2026-11-10 19:00:00 UTC-6730ab12.1f4-LOG:  ...". There is no user text in the prefix (time + hexadecimal session ID).
	azurePgDefaultPrefix = regexp.MustCompile(`(?s)^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? [A-Za-z+\-0-9]+)-([0-9a-f]+\.[0-9a-f]+)-([A-Z]+[0-9]?):\s+(.*)$`)
	azurePgAuthorized    = regexp.MustCompile(`^connection authorized: user=(\S+)(?: database=(\S+))?`)
	azurePgReceived      = regexp.MustCompile(`^connection received: host=(\S+)(?: port=(\d+))?`)
)

// azurePgResult: the result of the record.
type azurePgResult int

const (
	azurePgParsed   azurePgResult = iota // written as an event
	azurePgSkip                          // non-audit server log (checkpoint, autovacuum...): not written, counted
	azurePgUnparsed                      // unrecognized/ambiguous: to the queue in its raw form
)

// parseAzurePostgresLog converts a PostgreSQLLogs record. If the prefix is set to the RDS format (%t:%r:%u@%d:[%p]:) the RDS pgaudit parser (with its fake prefix
// protections) is used and the user/database/client come through; with the default prefix (%t-%c-) there is only the audit record, time and session ID.
// Login: the "connection authorized" (successful) and "password authentication failed" (failed) lines become session events.
func parseAzurePostgresLog(obj map[string]any) (RawLog, azurePgResult) {
	p := azureProps(obj)
	msg := strings.TrimRight(azureField(p, "message", "Message"), "\r\n")
	if msg == "" {
		return RawLog{}, azurePgUnparsed
	}
	server := azureResourceName(obj)
	finish := func(raw RawLog) (RawLog, azurePgResult) {
		raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "POSTGRESQL", "Microsoft", "Azure Database for PostgreSQL", "postgresql"
		raw.ServerHostname = firstNonEmpty(raw.ServerHostname, server)
		raw.ServiceName = firstNonEmpty(raw.ServiceName, server)
		raw.LogSource = firstNonEmpty(raw.LogSource, "azure:postgresql")
		raw.RawPayload = msg
		raw.awsRDSNative, raw.azureNative = false, true // the common pgaudit/server line parser sets the AWS flag; this event is from Azure
		if raw.SqlTimestamp == "" {
			raw.SqlTimestamp = normalizeEventTime(firstNonEmpty(azureField(p, "timestamp"), looseString(obj["time"])))
		}
		raw.IsParsed = true
		return raw, azurePgParsed
	}
	// 1) RDS-format prefix (the recommended setting): the hardened pgaudit parser.
	if strings.Contains(msg, "AUDIT: SESSION,") || strings.Contains(msg, "AUDIT: OBJECT,") {
		if raw, ok := parsePgAuditLine(msg); ok && raw.DbUser != "" {
			raw.Product = "" // finish sets the product name
			return finish(raw)
		} else if bt := strings.TrimSpace(azureField(p, "backend_type")); ok && bt != "" && bt != "client backend" && strings.Contains(msg, " UTC::@:[") {
			// The server's own background job (e.g. pg_qs_background_worker: Query Store, every 15 min): a pgaudit line with an empty identity. It is written as an event,
			// the program field is the type of the background job (real Azure, 12 November 2026).
			raw.Product, raw.SourceProgram = "", bt
			return finish(raw)
		}
	}
	// 2) A NON-pgaudit line with the RDS-format prefix: login, failed login, parameter change, client error (the same classifier as AWS).
	switch r, kind := parsePgServerLine(msg); kind {
	case pgServerEvent:
		return finish(r)
	case pgServerSkip:
		return RawLog{}, azurePgSkip
	}
	var raw RawLog
	var level, body string
	if cp := configuredPgPrefix(); cp != nil {
		// Customer-defined prefix (S7): a matcher anchored only to that format; if the split is ambiguous the line is not trusted (queue), the body is not interpreted.
		r, ok := cp.parse(msg)
		if !ok || r.untrusted {
			if r.untrusted || strings.Contains(msg, "AUDIT: ") {
				return RawLog{}, azurePgUnparsed
			}
			return RawLog{}, azurePgSkip
		}
		raw, level, body = r.raw, r.level, r.body
	} else {
		m := azurePgDefaultPrefix.FindStringSubmatch(msg)
		if m == nil {
			// The prefix is neither in RDS format nor in the default format: if it is an audit record it is a line with an ambiguous prefix (it may be a fake prefix) -> queue; otherwise a server log.
			if strings.Contains(msg, "AUDIT: ") {
				return RawLog{}, azurePgUnparsed
			}
			return RawLog{}, azurePgSkip
		}
		level, body = m[3], m[4]
		if t, ok := parsePgAuditTime(m[1]); ok {
			raw.SqlTimestamp = t.UTC().Format("2006-01-02 15:04:05.000")
		}
		raw.SessionId = m[2]
	}
	switch {
	case strings.HasPrefix(body, "AUDIT: "):
		a, ok := parsePgAuditLine(body)
		if !ok {
			return RawLog{}, azurePgUnparsed
		}
		a.SqlTimestamp, a.SessionId, a.Product = raw.SqlTimestamp, raw.SessionId, ""
		a.DbUser, a.DbName = firstNonEmpty(a.DbUser, raw.DbUser), firstNonEmpty(a.DbName, raw.DbName)
		a.ClientIp, a.ClientPort, a.ClientHostname = firstNonEmpty(a.ClientIp, raw.ClientIp), firstNonEmpty(a.ClientPort, raw.ClientPort), firstNonEmpty(a.ClientHostname, raw.ClientHostname)
		a.SourceProgram, a.ProcessId = firstNonEmpty(a.SourceProgram, raw.SourceProgram), firstNonEmpty(a.ProcessId, raw.ProcessId)
		return finish(a)
	case level == "LOG" && azurePgAuthorized.MatchString(body):
		am := azurePgAuthorized.FindStringSubmatch(body)
		raw.DbUser, raw.DbName = am[1], firstNonEmpty(am[2], raw.DbName)
		raw.RequestType, raw.QueryCategory, raw.Succeeded, raw.Verb = "SESSION_CONNECT", "AUTH", "TRUE", "CONNECT"
		return finish(raw)
	case level == "LOG" && pgDisconnect(&raw, body) && raw.DbUser != "":
		return finish(raw)
	case level == "LOG" && azurePgReceived.MatchString(body):
		// "connection received": not yet authenticated; no separate event is written (an authorized or failed line will come).
		return RawLog{}, azurePgSkip
	case level == "LOG" && pgDurationMetric(&raw, body):
		// Duration line: not an event, a statement measurement (S3).
		return finish(raw)
	case level == "FATAL" && strings.HasPrefix(body, "password authentication failed for user \""):
		user := strings.TrimPrefix(body, "password authentication failed for user \"")
		if i := strings.LastIndex(user, "\""); i >= 0 {
			user = user[:i]
		}
		raw.DbUser = user
		raw.RequestType, raw.QueryCategory, raw.Succeeded, raw.Verb = "SESSION_CONNECT", "AUTH", "FALSE", "FAILED_CONNECT"
		raw.Error = "password authentication failed"
		return finish(raw)
	case level == "FATAL" && pgConnRefusedMsg.MatchString(body):
		// Connection refusal (no pg_hba.conf entry, no role/database, connection limit...): a failed login, so that nothing is lost.
		pgFillRefusal(&raw, body)
		raw.RequestType, raw.QueryCategory, raw.Succeeded, raw.Verb = "SESSION_CONNECT", "AUTH", "FALSE", "FAILED_CONNECT"
		raw.Error = body
		if len(raw.Error) > 512 {
			raw.Error = raw.Error[:512]
		}
		return finish(raw)
	}
	return RawLog{}, azurePgSkip
}

// ---- Azure Database for MySQL flexible server (MySqlAuditLogs) ----

func looksLikeAzureMySQLAudit(obj map[string]any) bool {
	if strings.EqualFold(looseString(obj["category"]), "MySqlAuditLogs") {
		return true
	}
	if azureResourceKind(obj) != "mysql" {
		return false
	}
	p := azureProps(obj)
	return azureField(p, "event_class", "EventClass") != ""
}

// mysqlField looks the field up in three spellings: event_class / event_class_s (azureField suffixes) / EventClass.
func mysqlField(p map[string]any, snake string) string {
	camel := ""
	for _, part := range strings.Split(snake, "_") {
		if part != "" {
			camel += strings.ToUpper(part[:1]) + part[1:]
		}
	}
	return azureField(p, snake, camel)
}

// parseAzureMySQLAudit converts a MySqlAuditLogs record to RawLog.
func parseAzureMySQLAudit(obj map[string]any) (RawLog, bool) {
	p := azureProps(obj)
	class := strings.ToLower(mysqlField(p, "event_class"))
	sub := strings.ToUpper(strings.TrimSpace(mysqlField(p, "event_subclass")))
	var raw RawLog
	raw.DbUser = mysqlField(p, "user")
	raw.ClientIp = mysqlField(p, "ip")
	raw.ClientHostname = mysqlField(p, "host")
	raw.DbName = mysqlField(p, "db")
	raw.SessionId = firstNonEmpty(mysqlField(p, "connection_id"), mysqlField(p, "thread_id"))
	raw.SqlQuery = mysqlField(p, "sql_text")
	if t := mysqlEventTime(firstNonEmpty(mysqlField(p, "event_time"), looseString(obj["time"]))); t != "" {
		raw.SqlTimestamp = t
	}
	code := firstNonEmpty(mysqlField(p, "error_code"), mysqlField(p, "status"))
	if code != "" {
		if n, err := strconv.ParseFloat(code, 64); err == nil {
			raw.Succeeded = map[bool]string{true: "TRUE", false: "FALSE"}[n == 0]
			if n != 0 {
				raw.Error = "error_code " + strconv.FormatFloat(n, 'f', -1, 64)
			}
		}
	}
	switch {
	case strings.Contains(class, "connection"):
		raw.QueryCategory = "AUTH"
		switch sub {
		case "DISCONNECT":
			raw.RequestType, raw.Verb = "SESSION_DISCONNECT", "DISCONNECT"
		case "CHANGE USER":
			raw.RequestType, raw.Verb = "SESSION_CONNECT", "CHANGE_USER"
		default:
			raw.RequestType, raw.Verb = "SESSION_CONNECT", "CONNECT"
			if raw.Succeeded == "FALSE" {
				raw.Verb = "FAILED_CONNECT"
			}
		}
	case strings.Contains(class, "table_access"):
		raw.Verb = sub // READ / INSERT / UPDATE / DELETE
		if t := firstNonEmpty(mysqlField(p, "table"), azureField(p, "TableName", "table_name")); t != "" {
			raw.Objects = t
			if raw.DbName != "" {
				raw.Objects = raw.DbName + "." + t
			}
		}
	default: // general_log and unrecognized classes: if there is SQL text it is written as a statement
		if raw.SqlQuery != "" {
			raw.Verb = sqlFirstWordUpper(raw.SqlQuery)
		}
	}
	if raw.RequestType == "" {
		raw.RequestType = "DB_SQL"
	}
	server := azureResourceName(obj)
	raw.ServerHostname, raw.ServiceName = server, server
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "MYSQL", "Microsoft", "Azure Database for MySQL", "mysql"
	raw.RuleDescription = strings.TrimSpace(class + " " + strings.ToLower(sub))
	raw.LogSource = "azure:mysql"
	if !isValidRawLog(&raw) {
		return RawLog{}, false
	}
	raw.IsParsed = true
	return raw, true
}

// mysqlEventTime: text like "2026-11-10T19:00:00Z" or epoch seconds (Log Analytics event_time_t / numeric field) -> RawLog time format.
func mysqlEventTime(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil && n > 1e9 {
		sec := int64(n)
		if n > 1e12 { // milisaniye
			return time.UnixMilli(int64(n)).UTC().Format("2006-01-02 15:04:05.000")
		}
		return time.Unix(sec, 0).UTC().Format("2006-01-02 15:04:05.000")
	}
	return normalizeEventTime(s)
}

// azureSQLProduct gives the product name of a SQLSecurityAuditEvents record from the resource type (Managed Instance and Synapse use the same schema).
func azureSQLProduct(obj map[string]any) string {
	switch azureResourceKind(obj) {
	case "sqlmi":
		return "Azure SQL Managed Instance"
	case "synapse":
		return "Azure Synapse Analytics"
	}
	return "Azure SQL Database"
}

// mergeAzureMySQLBatch reduces the MySQL audit events in the same record group (a single Event Hub message) to ONE event per statement. On real Azure
// (12 November 2026, spaincentral, MySQL 8.0.21) with audit_log_events=CONNECTION,GENERAL,TABLE_ACCESS, for every statement:
//   - general_log/LOG (error_code 0, the statement was received) and, if it errors, general_log/ERROR (error_code != 0) AFTER it is written;
//   - for DML, additionally a table_access_log (READ/INSERT/UPDATE/DELETE, the same sql_text) is written for each table.
//
// A matching ERROR event makes the statement event failed, a table_access event adds the table name (Objects) to the statement event; a matching secondary event is not written and is
// counted as a built-in drop (Pipeline -> Flow). An event whose partner is not in this group (e.g. only TABLE_ACCESS is on) stays as is: data is not lost.
// The matching key is the session (thread_id = connection_id) + the SQL text; if the same text repeats in the same session it is bound to the latest LOG event.
func mergeAzureMySQLBatch(out []RawLog) {
	type key struct{ sess, sql string }
	var last map[key]int
	for i := range out {
		r := &out[i]
		if r.LogSource != "azure:mysql" || r.Ignored || !r.IsParsed || r.SqlQuery == "" {
			continue
		}
		k := key{r.SessionId, r.SqlQuery}
		switch {
		case r.RuleDescription == "general_log log":
			if last == nil {
				last = map[key]int{}
			}
			last[k] = i
		case r.RuleDescription == "general_log error":
			if j, ok := last[k]; ok {
				out[j].Succeeded, out[j].Error = "FALSE", r.Error
				*r = RawLog{Ignored: true, IsParsed: true, LogSource: "azure:mysql"}
				countDrop(DropKindBuiltin, "azure_mysql_merged", 1)
			}
		case strings.HasPrefix(r.RuleDescription, "table_access_log"):
			if j, ok := last[k]; ok {
				if r.Objects != "" && !containsCSV(out[j].Objects, r.Objects) {
					out[j].Objects = strings.TrimPrefix(out[j].Objects+","+r.Objects, ",")
				}
				*r = RawLog{Ignored: true, IsParsed: true, LogSource: "azure:mysql"}
				countDrop(DropKindBuiltin, "azure_mysql_merged", 1)
			}
		}
	}
}

func containsCSV(list, item string) bool {
	for _, s := range strings.Split(list, ",") {
		if s == item {
			return true
		}
	}
	return false
}

// ---- Azure Cosmos DB for MongoDB (RU) -- MongoRequests ----
//
// Real Azure (12 November 2026): category "MongoRequests", operationName Insert/Find/Update/Delete/Ping/EndSessions..., properties: databaseName,
// collectionName (may be "<empty>"), address (client IP), userAgent (JSON array; the first item is the application name), errorCode ("0" successful), duration (ms),
// requestCharge (RU), authorizationTokenType (PrimaryMasterKey... -- the connection is made with the account key, there is no user name; userId only with Entra RBAC),
// piiCommandText (the full text of the command if diagnosticLogSettings.enableFullTextQuery=True on the account: {"request":"{ "insert" : "invoices", ... }"}).
// A failed authentication is not written in this category. The command is converted to Guardium's Mongo format (<db>.<collection>.<command>({...}); commands without a collection
// <db>.$cmd.<command>) -- the category and collection are derived with classifyMongoCommand.

var (
	cosmosCmdName = regexp.MustCompile(`^\{\s*"([A-Za-z$][A-Za-z0-9_$]*)"\s*:`)
	cosmosLSID    = regexp.MustCompile(`"lsid"\s*:\s*\{\s*"id"\s*:\s*CSUUID\("([0-9a-fA-F-]{36})"\)`)
	// vCore: "lsid": { "id": Binary(0x4, <base64 16 bayt>) }
	cosmosLSIDBin = regexp.MustCompile(`"lsid"\s*:\s*\{\s*"id"\s*:\s*Binary\(0x4,\s*([A-Za-z0-9+/]{22}==)\)`)
	// SCRAM client first message (saslStart payload): "n,,n=<user>,r=<nonce>"
	cosmosSASLPayload = regexp.MustCompile(`"saslStart"\s*:\s*1.*?"payload"\s*:\s*Binary\(0x0,\s*([A-Za-z0-9+/=]+)\)`)
)

// cosmosLSIDFrom: the session ID in the Mongo request (RU: CSUUID("..."), vCore: Binary(0x4, base64)).
func cosmosLSIDFrom(req string) string {
	if m := cosmosLSID.FindStringSubmatch(req); m != nil {
		return strings.ToLower(m[1])
	}
	if m := cosmosLSIDBin.FindStringSubmatch(req); m != nil {
		if b, err := base64.StdEncoding.DecodeString(m[1]); err == nil && len(b) == 16 {
			return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
		}
	}
	return ""
}

// cosmosSASLUser: the user name in the SCRAM payload of the saslStart request (contains no password: the client's first message carries only the name and a random value).
func cosmosSASLUser(req string) string {
	m := cosmosSASLPayload.FindStringSubmatch(req)
	if m == nil {
		return ""
	}
	b, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		return ""
	}
	s := string(b)
	i := strings.Index(s, "n=")
	if !strings.HasPrefix(s, "n,") && !strings.HasPrefix(s, "y,") || i < 0 {
		return ""
	}
	u := s[i+2:]
	if j := strings.IndexByte(u, ','); j >= 0 {
		u = u[:j]
	}
	return strings.NewReplacer("=2C", ",", "=3D", "=").Replace(u)
}

func looksLikeAzureCosmosMongo(obj map[string]any) bool {
	switch c := looseString(obj["category"]); {
	case strings.EqualFold(c, "MongoRequests"):
		return azureResourceKind(obj) == "cosmos"
	case strings.EqualFold(c, "vCoreMongoRequests"):
		// Cosmos DB for MongoDB vCore (real Azure, 12 November 2026): the same fields; piiCommandText is valid JSON, userId is the real user name after
		// login, a failed login comes as SaslContinue errorCode 18 (AuthenticationFailed).
		return azureResourceKind(obj) == "cosmos-vcore"
	}
	return false
}

func cosmosEmpty(s string) string {
	s = strings.TrimSpace(s)
	if s == "<empty>" {
		return ""
	}
	return s
}

func parseAzureCosmosMongo(obj map[string]any) (RawLog, bool) {
	p := azureProps(obj)
	op := strings.TrimSpace(looseString(obj["operationName"]))
	db := cosmosEmpty(azureField(p, "databaseName"))
	coll := cosmosEmpty(azureField(p, "collectionName"))
	if op == "" || db == "" {
		return RawLog{}, false
	}
	req := strings.TrimSpace(azureField(p, "piiCommandText"))
	var wrapped struct {
		Request string `json:"request"`
	}
	if json.Unmarshal([]byte(req), &wrapped) == nil && wrapped.Request != "" {
		req = strings.TrimSpace(wrapped.Request) // vCore: valid JSON
	} else if strings.HasPrefix(req, `{"request":"`) {
		// RU: inner quotes unescaped (not valid JSON)
		req = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(req, `{"request":"`)), `"}`))
	}
	cmd := ""
	if m := cosmosCmdName.FindStringSubmatch(req); m != nil {
		cmd = m[1]
	}
	if cmd == "" { // full text off: from the operation name (Insert -> insert)
		cmd = strings.ToLower(op[:1]) + op[1:]
	}
	var raw RawLog
	ns := db + ".$cmd"
	if coll != "" {
		ns = db + "." + coll
		raw.Objects = db + "." + coll
	}
	raw.SqlQuery = ns + "." + cmd + "(" + req + ")"
	raw.Verb = cmd
	raw.DbName = db
	raw.DbUser = firstNonEmpty(cosmosEmpty(azureField(p, "userId")), cosmosEmpty(azureField(p, "authorizationTokenType")))
	raw.ClientIp = cosmosEmpty(azureField(p, "address"))
	var ua []any
	if json.Unmarshal([]byte(azureField(p, "userAgent")), &ua) == nil && len(ua) > 0 {
		raw.SourceProgram = looseString(ua[0])
	}
	raw.SessionId = cosmosLSIDFrom(req)
	raw.azureActivityID = azureField(p, "activityId")
	if raw.DbUser == "" {
		raw.DbUser = cosmosSASLUser(req)
	}
	if code := strings.TrimSpace(azureField(p, "errorCode")); code != "" {
		raw.Succeeded = map[bool]string{true: "TRUE", false: "FALSE"}[code == "0"]
		if code != "0" {
			raw.Error = "errorCode " + code
		}
	}
	raw.ResponseLength = strings.TrimSpace(azureField(p, "responseLength"))
	raw.ResponseTime = strings.TrimSpace(azureField(p, "duration")) // ms (fractional)
	raw.SqlTimestamp = normalizeEventTime(looseString(obj["time"]))
	raw.RequestType = "DB_SQL"
	raw.RuleDescription = "cosmos mongo " + strings.ToLower(op)
	server := azureResourceName(obj)
	raw.ServerHostname, raw.ServiceName = server, server
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "MONGODB", "Microsoft", "Azure Cosmos DB for MongoDB", "mongodb"
	raw.LogSource = "azure:cosmos-mongo"
	if azureResourceKind(obj) == "cosmos-vcore" {
		raw.Product, raw.LogSource = "Azure Cosmos DB for MongoDB vCore", "azure:cosmos-mongo-vcore"
	}
	// Authentication steps (SCRAM): a failed SaslStart/SaslContinue is a failed login (vCore errorCode 18 = AuthenticationFailed).
	if lc := strings.ToLower(cmd); lc == "saslstart" || lc == "saslcontinue" || lc == "authenticate" {
		raw.RequestType, raw.QueryCategory = "SESSION_CONNECT", "AUTH"
		if raw.Succeeded == "FALSE" {
			raw.Verb = "FAILED_CONNECT"
			if raw.Error == "errorCode 18" {
				raw.Error = "errorCode 18 (AuthenticationFailed)"
			}
		}
	}
	raw.azureNative = true
	if !isValidRawLog(&raw) {
		return RawLog{}, false
	}
	raw.IsParsed = true
	return raw, true
}

// ---- Azure Cosmos DB for NoSQL -- DataPlaneRequests + QueryRuntimeStatistics ----
//
// Real Azure (12 November 2026): DataPlaneRequests for every request (operationName Create/Read/Query/Update/Delete..., requestResourceId document path,
// statusCode, duration ms, clientIpAddress, userAgent, authTokenType/keyType -- "Invalid" for a wrong key, aadPrincipalId with Entra). The query
// text comes in a separate QueryRuntimeStatistics record (querytext {"query","parameters"}, numberofrowsreturned; the same activityId; the address is
// the gateway's). The two records in the same Event Hub message are reduced to a single event with mergeAzureCosmosBatch.

func looksLikeAzureCosmosNoSQL(obj map[string]any) bool {
	c := looseString(obj["category"])
	return (strings.EqualFold(c, "DataPlaneRequests") || strings.EqualFold(c, "QueryRuntimeStatistics")) && azureResourceKind(obj) == "cosmos"
}

var cosmosDML = map[string]bool{"create": true, "upsert": true, "replace": true, "update": true, "patch": true, "delete": true, "batch": true}
var cosmosRead = map[string]bool{"read": true, "readfeed": true, "query": true, "sqlquery": true}

func parseAzureCosmosNoSQL(obj map[string]any) (RawLog, bool) {
	p := azureProps(obj)
	var raw RawLog
	raw.azureActivityID = firstNonEmpty(azureField(p, "activityId"), azureField(p, "activityid"))
	// Session field = activityId: there is no session in NoSQL; the request (DataPlaneRequests) and query text (QueryRuntimeStatistics) records in the real flow
	// often arrive in DIFFERENT Event Hub partitions (hence different workers) and cannot be merged -- they are matched by the same activityId.
	raw.SessionId = raw.azureActivityID
	raw.DbName = firstNonEmpty(azureField(p, "databaseName"), azureField(p, "databasename"))
	coll := firstNonEmpty(azureField(p, "collectionName"), azureField(p, "collectionname"))
	if raw.DbName != "" && coll != "" {
		raw.Objects = raw.DbName + "." + coll
	}
	raw.SqlTimestamp = normalizeEventTime(looseString(obj["time"]))
	raw.ResponseTime = strings.TrimSpace(azureField(p, "duration"))
	if strings.EqualFold(looseString(obj["category"]), "QueryRuntimeStatistics") {
		var q struct {
			Query      string          `json:"query"`
			Parameters json.RawMessage `json:"parameters"`
		}
		qt := azureField(p, "querytext")
		if json.Unmarshal([]byte(qt), &q) != nil || strings.TrimSpace(q.Query) == "" {
			q.Query = qt
		}
		raw.SqlQuery = strings.TrimSpace(q.Query)
		if len(q.Parameters) > 0 && string(q.Parameters) != "null" && string(q.Parameters) != "[]" {
			raw.BindVarVal = string(q.Parameters)
		}
		raw.ReturnedDataCount = azureField(p, "numberofrowsreturned")
		raw.DbUser = azureField(p, "aadprincipalid")
		raw.Verb, raw.QueryCategory = "QUERY", "DQL_SELECT"
		raw.RuleDescription = "cosmos nosql query statistics" // if not merged: the query text of the request event with the same activityId
	} else {
		op := strings.TrimSpace(looseString(obj["operationName"]))
		if op == "" {
			return RawLog{}, false
		}
		lop := strings.ToLower(op)
		raw.Verb = strings.ToUpper(op)
		raw.SqlQuery = raw.Verb + " " + azureField(p, "requestResourceId")
		switch {
		case cosmosDML[lop]:
			raw.QueryCategory = "DML_MODIFY"
		case cosmosRead[lop]:
			raw.QueryCategory = "DQL_SELECT"
		}
		raw.ClientIp = azureField(p, "clientIpAddress")
		raw.SourceProgram = azureField(p, "userAgent")
		raw.DbUser = firstNonEmpty(azureField(p, "aadPrincipalId"), azureField(p, "authTokenType"))
		raw.ResponseLength = azureField(p, "responseLength")
		raw.RuleDescription = "cosmos nosql " + lop
		if code, err := strconv.Atoi(strings.TrimSpace(azureField(p, "statusCode"))); err == nil {
			raw.Succeeded = map[bool]string{true: "TRUE", false: "FALSE"}[code < 400]
			if code >= 400 {
				raw.Error = "HTTP " + strconv.Itoa(code)
			}
			if code == 401 || code == 403 {
				// Wrong key / unauthorized token: failed authentication (counted in the login failure count).
				raw.RequestType, raw.QueryCategory, raw.Verb = "SESSION_CONNECT", "AUTH", "FAILED_CONNECT"
			}
		}
	}
	if raw.RequestType == "" {
		raw.RequestType = "DB_SQL"
	}
	server := azureResourceName(obj)
	raw.ServerHostname, raw.ServiceName = server, server
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "COSMOSDB", "Microsoft", "Azure Cosmos DB for NoSQL", "https"
	raw.LogSource = "azure:cosmos-nosql"
	raw.azureNative = true
	if !isValidRawLog(&raw) {
		return RawLog{}, false
	}
	raw.IsParsed = true
	return raw, true
}

// cosmosVCoreConn: the connection-specific part of the vCore activityId (the last 8 hex digits are the request sequence within the connection; real Azure, 12 November 2026:
// requests of the same connection ...-71f600000006, ...-71f600000007).
func cosmosVCoreConn(activityID string) string {
	if len(activityID) != 36 {
		return ""
	}
	return activityID[:28]
}

// mergeAzureCosmosBatch: Query (DataPlaneRequests) and QueryRuntimeStatistics records with the same activityId become a single event -- the query text,
// parameters and returned row count are added to the DataPlaneRequests event that has the client IP, the statistics record is not written (azure_cosmos_merged is counted).
// A record whose partner is not in this message stays as is.
func mergeAzureCosmosBatch(out []RawLog) {
	// vCore: requests before authentication and in a failed login have no user; the known user of the same connection (activityId prefix)
	// (from the saslStart payload or later requests) is written. If there is no session ID the connection ID is used.
	conns := map[string]string{}
	for i := range out {
		r := &out[i]
		if r.LogSource == "azure:cosmos-mongo-vcore" && !r.Ignored && r.DbUser != "" {
			if c := cosmosVCoreConn(r.azureActivityID); c != "" && conns[c] == "" {
				conns[c] = r.DbUser
			}
		}
	}
	for i := range out {
		r := &out[i]
		if r.LogSource != "azure:cosmos-mongo-vcore" || r.Ignored {
			continue
		}
		c := cosmosVCoreConn(r.azureActivityID)
		if r.DbUser == "" && c != "" {
			r.DbUser = conns[c]
		}
		if r.SessionId == "" && c != "" {
			r.SessionId = c
		}
	}
	var dp map[string]int
	for i := range out {
		r := &out[i]
		if r.LogSource == "azure:cosmos-nosql" && r.azureActivityID != "" && r.RuleDescription != "cosmos nosql query statistics" {
			if dp == nil {
				dp = map[string]int{}
			}
			dp[r.azureActivityID] = i
		}
	}
	for i := range out {
		r := &out[i]
		if r.LogSource != "azure:cosmos-nosql" || r.RuleDescription != "cosmos nosql query statistics" {
			continue
		}
		j, ok := dp[r.azureActivityID]
		if !ok {
			continue
		}
		out[j].SqlQuery, out[j].BindVarVal, out[j].ReturnedDataCount = r.SqlQuery, r.BindVarVal, r.ReturnedDataCount
		*r = RawLog{Ignored: true, IsParsed: true, LogSource: "azure:cosmos-nosql"}
		countDrop(DropKindBuiltin, "azure_cosmos_merged", 1)
	}
}

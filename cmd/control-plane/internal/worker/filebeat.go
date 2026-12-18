// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/cmdclass"
)

// Filebeat path: the MongoDB/Couchbase native audit logs on .128 arrive via Filebeat
// (filestream input) in the Kafka "filebeat-db-logs" topic as a JSON envelope.
// This file recognises the envelope and converts the inner audit JSON into the RawLog schema.

// filebeatKafkaTopic: the single topic that external Filebeat clients (qs-filebeat) write to; only the Filebeat envelope is accepted on this topic (see appendDecoded).
const filebeatKafkaTopic = "filebeat-db-logs"

type filebeatEnvelope struct {
	Message  string `json:"message"`
	Metadata *struct {
		Beat string `json:"beat"`
	} `json:"@metadata"`
	Input *struct {
		Type string `json:"type"`
	} `json:"input"`
	Agent *struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"agent"`
	Host *struct {
		Name     string   `json:"name"`
		Hostname string   `json:"hostname"`
		IP       []string `json:"ip"`
	} `json:"host"`
	Log *struct {
		// Offset and file identity (fingerprint / inode): the source position; does not change on resend (selfmanagedident.go).
		Offset json.Number `json:"offset"`
		File   *struct {
			Path        string  `json:"path"`
			Fingerprint string  `json:"fingerprint"`
			Inode       flexStr `json:"inode"`
			DeviceID    flexStr `json:"device_id"`
		} `json:"file"`
	} `json:"log"`
	// Event.Timezone: the Filebeat add_locale processor ("+03:00"); the zone in which audit times without a zone are interpreted (mysqlselfmanaged.go).
	Event *struct {
		Timezone string `json:"timezone"`
	} `json:"event"`
	// Winlog: Winlogbeat'in Windows olay nesnesi (self-managed SQL Server 33205; mssqlselfmanaged.go).
	Winlog json.RawMessage `json:"winlog"`
}

type mongoEndpoint struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
}

type mongoAuditEvent struct {
	Atype  string          `json:"atype"`
	Ts     json.RawMessage `json:"ts"`
	Local  mongoEndpoint   `json:"local"`
	Remote mongoEndpoint   `json:"remote"`
	Users  []struct {
		User string `json:"user"`
		DB   string `json:"db"`
	} `json:"users"`
	Param  map[string]interface{} `json:"param"`
	Result int                    `json:"result"`
}

type couchbaseEndpoint struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
}

type couchbaseAuditEvent struct {
	Description string          `json:"description"`
	ID          int             `json:"id"`
	Name        string          `json:"name"`
	Timestamp   string          `json:"timestamp"`
	Statement   string          `json:"statement"`
	Status      string          `json:"status"`
	Errors      json.RawMessage `json:"errors"`
	RequestID   string          `json:"requestId"`
	SessionID   string          `json:"sessionid"`
	RawURL      string          `json:"raw_url"`
	Method      string          `json:"method"`
	Node        string          `json:"node"`
	Bucket      string          `json:"bucket"`
	Buckets     []string        `json:"buckets"`
	RealUserID  *struct {
		Domain string `json:"domain"`
		User   string `json:"user"`
	} `json:"real_userid"`
	Local   *couchbaseEndpoint `json:"local"`
	Remote  *couchbaseEndpoint `json:"remote"`
	Metrics *struct {
		ResultCount   *int   `json:"resultCount"`
		MutationCount *int   `json:"mutationCount"`
		ElapsedTime   string `json:"elapsedTime"`
		ExecutionTime string `json:"executionTime"`
	} `json:"metrics"`
}

var mongoReadCommands = map[string]bool{
	"find": true, "aggregate": true, "count": true, "distinct": true,
	"getMore": true, "listCollections": true, "listIndexes": true, "mapReduce": true,
}

var mongoWriteCommands = map[string]bool{
	"insert": true, "update": true, "delete": true, "findAndModify": true,
	"findandmodify": true, "bulkWrite": true,
}

// tryDecodeFilebeat: returns true if the message is a Filebeat envelope and converts it into a RawLog.
// Envelopes that cannot be decoded go to the unparsed_logs_queue path with IsParsed=false.
func tryDecodeFilebeat(value []byte) (RawLog, bool) {
	// The envelope must contain one of the values "filebeat" or "filestream"; otherwise no structured parsing is done.
	if !bytes.Contains(value, []byte("filebeat")) && !bytes.Contains(value, []byte("filestream")) && !bytes.Contains(value, []byte("winlogbeat")) {
		return RawLog{}, false
	}
	var env filebeatEnvelope
	if err := json.Unmarshal(value, &env); err != nil {
		return RawLog{}, false
	}
	isFilebeat := (env.Metadata != nil && env.Metadata.Beat == "filebeat") ||
		(env.Input != nil && env.Input.Type == "filestream") ||
		(env.Agent != nil && env.Agent.Type == "filebeat") || isWinlogbeatEnvelope(env)
	if !isFilebeat {
		return RawLog{}, false
	}
	return mapFilebeatEvent(env), true
}

// mapFilebeatEvent: converts the envelope into an event; events of engines on the own server get an identity from the source position (if the same line is resent the same
// identity, two identical lines at different positions are two events). The MongoDB / Couchbase identity does not change.
func mapFilebeatEvent(env filebeatEnvelope) RawLog {
	r := mapFilebeatEventCore(env)
	if r.SequenceOrOffset == "" && isSelfManagedEvent(r) {
		r.SequenceOrOffset = filebeatPositionID(env)
	}
	// A dropped server record (not an event, it is counted) also updates the server's "last audit record" time (auditheartbeat.go).
	if r.Ignored && r.IsParsed && strings.HasPrefix(r.LogSource, "filebeat:") {
		r.hbAsset = strings.TrimPrefix(r.LogSource, "filebeat:")
	}
	return r
}

func mapFilebeatEventCore(env filebeatEnvelope) RawLog {
	host := ""
	switch {
	case env.Host != nil && env.Host.Name != "":
		host = env.Host.Name
	case env.Host != nil && env.Host.Hostname != "":
		host = env.Host.Hostname
	case env.Agent != nil:
		host = env.Agent.Name
	}
	now := time.Now().UTC()
	raw := RawLog{
		ReceivedAt:     now.Format("2006-01-02T15:04:05.000Z"),
		LogSource:      "filebeat",
		RawPayload:     env.Message,
		IsParsed:       false,
		AffectedTables: make([]string, 0),
	}
	// sender_ip semantics as in Guardium: the first LAN IP of the Filebeat host
	// that sends the log (integrations match by IP, the hostname stays in source).
	if env.Host != nil {
		for _, ip := range env.Host.IP {
			if !strings.HasPrefix(ip, "127.") && !strings.Contains(ip, ":") && ip != "" {
				raw.SenderIp = ip
				break
			}
		}
	}
	if host != "" {
		raw.LogSource = "filebeat:" + host
	}
	source := raw.LogSource
	inner := strings.TrimSpace(env.Message)
	// MySQL/MariaDB slow query log block (multi-line join): not an event, a statement measurement (S4; flushBatch separates it).
	if slow, ok := parseMySQLSlowBlock(inner); ok {
		slow.ReceivedAt, slow.SenderIp, slow.LogSource, slow.Source = raw.ReceivedAt, raw.SenderIp, source, source
		slow.ServerHostname = host
		slow.AffectedTables = raw.AffectedTables
		return slow
	}
	if ev, ok := mssqlWinlogEvent(env, env.Winlog, host, source, raw); ok {
		return ev
	}
	if !strings.HasPrefix(inner, "{") {
		if ev, ok := oracleFilebeatEvent(inner, host, source, raw, false); ok {
			return ev
		}
		// PostgreSQL log on the own server (multi-line statements are joined with "\n" by Filebeat multiline): parsed live with the parser on the CloudWatch path;
		// every line whose prefix format is not recognised (other sources) stays raw as before. Server = Filebeat host.name.
		if pg, kind := parseSelfManagedPostgresLineLoc(inner, hanaLoc(filebeatTZ(env))); kind == pgServerEvent {
			pg.ReceivedAt, pg.SenderIp, pg.LogSource, pg.Source = raw.ReceivedAt, raw.SenderIp, source, source
			pg.ServerHostname = host
			pg.RawPayload = env.Message
			pg.AffectedTables = raw.AffectedTables
			pg.Signature = filebeatSignature(pg)
			return pg
		} else if kind == pgServerSkip {
			countDrop(DropKindBuiltin, "postgres_server_log", 1)
			raw.Ignored, raw.IsParsed = true, true
		} else if hn, hk := parseSelfManagedHanaLine(inner, hanaTransportLoc(filebeatTZ(env))); hk == pgServerEvent {
			// SAP HANA audit record (CSV/syslog layout, from a file): if the timestamp has no zone, Filebeat event.timezone, if that is missing too, UTC.
			hn.ReceivedAt, hn.SenderIp, hn.LogSource, hn.Source = raw.ReceivedAt, raw.SenderIp, source, source
			hn.ServerHostname = firstNonEmpty(hn.ServerHostname, host)
			hn.RawPayload = env.Message
			hn.AffectedTables = raw.AffectedTables
			hn.Signature = filebeatSignature(hn)
			return hn
		} else if my, kind := mysqlFilebeatEvent(env, inner, raw, host); kind == pgServerEvent {
			return my
		} else if kind == pgServerSkip {
			raw.Ignored, raw.IsParsed = true, true
		}
		return raw
	}
	// MySQL family JSON audit record (Percona audit_log single line; audit_log_filter indented, may end with ","): strict recognition, it does not touch other JSON.
	if my, kind := mysqlFilebeatEvent(env, inner, raw, host); kind == pgServerEvent {
		return my
	} else if kind == pgServerSkip {
		raw.Ignored, raw.IsParsed = true, true
		return raw
	}

	var sniff map[string]json.RawMessage
	if err := json.Unmarshal([]byte(inner), &sniff); err != nil {
		return raw
	}

	if looksLikeOracleExport(sniff) {
		if ev, ok := oracleFilebeatEvent(inner, host, source, raw, true); ok {
			return ev
		}
	}
	if looksLikeMSSQLExport(sniff) {
		if ev, ok := mssqlExportEvent(inner, host, source, raw); ok {
			return ev
		}
	}
	if looksLikeHanaExport(sniff) {
		// SAP HANA export job (SYS.AUDIT_LOG row): identity from the row's own keys, time from HANA's own UTC offset.
		if hn, ok := parseHanaExportRow(inner, host); ok {
			hn.ReceivedAt, hn.SenderIp, hn.LogSource, hn.Source = raw.ReceivedAt, raw.SenderIp, source, source
			hn.AffectedTables = raw.AffectedTables
			hn.Signature = filebeatSignature(hn)
			return hn
		}
	}

	var parsed bool
	if isMongoSlowQuery(sniff) {
		// mongod "Slow query" line: statement measurement (S4).
		parsed = mapMongoSlow(inner, host, &raw)
	} else if _, ok := sniff["atype"]; ok {
		parsed = mapMongoAudit(inner, host, &raw)
	} else if _, ok := sniff["real_userid"]; ok {
		parsed = mapCouchbaseAudit(inner, host, &raw)
	}
	if !parsed {
		return raw
	}

	raw.IsParsed = true
	raw.Source = source
	raw.Signature = filebeatSignature(raw)
	return raw
}

func mapMongoAudit(line string, host string, raw *RawLog) bool {
	var ev mongoAuditEvent
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		return false
	}

	ts, ok := parseMongoTimestamp(ev.Ts)
	if !ok {
		return false
	}

	dbUser := "unknown"
	if len(ev.Users) > 0 && ev.Users[0].User != "" {
		dbUser = ev.Users[0].User
	} else if u, ok := ev.Param["user"].(string); ok && u != "" {
		// In events where users[] is empty, such as a failed authenticate, the attempted user
		// is carried in param.
		dbUser = u
	}

	ns, _ := ev.Param["ns"].(string)
	command := ev.Atype
	if c, ok := ev.Param["command"].(string); ok && c != "" {
		command = c
	}
	argsJSON := ""
	if args, ok := ev.Param["args"]; ok {
		if b, err := json.Marshal(args); err == nil {
			argsJSON = truncateForQuery(string(b))
		}
	}

	queryParts := make([]string, 0, 3)
	if command != "" {
		queryParts = append(queryParts, command)
	}
	if ns != "" {
		queryParts = append(queryParts, ns)
	}
	if argsJSON != "" && argsJSON != "{}" {
		queryParts = append(queryParts, argsJSON)
	}

	dbName := ns
	affected := make([]string, 0)
	if i := strings.Index(ns, "."); i > 0 {
		dbName = ns[:i]
		if len(ns) > i+1 {
			affected = append(affected, ns)
		}
	}

	category := "UNKNOWN"
	requestType := "DB_SQL"
	switch {
	case ev.Atype == "authenticate" || ev.Atype == "logout":
		category, requestType = "AUTH", "SESSION_CONNECT"
	case mongoReadCommands[command]:
		category = "DQL_SELECT"
	case mongoWriteCommands[command]:
		category = "DML_MODIFY"
	case strings.HasPrefix(ev.Atype, "create") || strings.HasPrefix(ev.Atype, "drop") ||
		strings.HasPrefix(ev.Atype, "rename") || ev.Atype == "createIndexes" || ev.Atype == "dropIndexes":
		category = "DDL"
	default:
		// The remaining commands (hello, buildInfo, commitTransaction, createUser...) from the MongoDB dictionary / common table on the Guardium path.
		if c := mongoCategory(command); c != "" {
			category = c
		}
	}

	succeeded := "1"
	errStr := ""
	if ev.Result != 0 {
		succeeded = "0"
		errStr = fmt.Sprintf("audit result code %d", ev.Result)
	}

	raw.Time = ts.UTC().Format(time.RFC3339Nano)
	raw.TimeMills = strconv.FormatInt(ts.UnixMilli(), 10)
	raw.SqlTimestamp = ts.UTC().Format("2006-01-02 15:04:05.000") // text without a zone is treated as UTC; it must not depend on the server's time zone
	raw.RuleDescription = ev.Atype
	raw.ClientIp = ev.Remote.IP
	raw.ClientPort = strconv.Itoa(ev.Remote.Port)
	raw.ServerIp = ev.Local.IP
	raw.ServerPort = strconv.Itoa(ev.Local.Port)
	raw.ServerHostname = host
	raw.ServerType = "MONGODB"
	raw.LogSource = "MONGODB"
	raw.DbUser = dbUser
	raw.DbName = dbName
	raw.DbProtocol = "mongodb"
	raw.RequestType = requestType
	raw.SqlQuery = strings.Join(queryParts, " ")
	raw.Verb = ev.Atype
	raw.Succeeded = succeeded
	raw.Error = errStr
	raw.Vendor = "MongoDB"
	raw.Product = "MongoDB Enterprise"
	raw.QueryCategory = category
	raw.AffectedTables = affected
	raw.RawPayload = line
	return true
}

func mapCouchbaseAudit(line string, host string, raw *RawLog) bool {
	var ev couchbaseAuditEvent
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		return false
	}

	ts, ok := parseAuditTimestamp(ev.Timestamp)
	if !ok {
		return false
	}

	dbUser := "anonymous"
	if ev.RealUserID != nil && ev.RealUserID.User != "" {
		dbUser = ev.RealUserID.User
	}

	sqlQuery := ev.Statement
	if sqlQuery == "" {
		if ev.Method != "" || ev.RawURL != "" {
			sqlQuery = strings.TrimSpace(ev.Method + " " + ev.RawURL)
		} else {
			sqlQuery = ev.Name
		}
	}

	bucket := ev.Bucket
	if bucket == "" && len(ev.Buckets) > 0 {
		bucket = ev.Buckets[0]
	}
	if bucket == "" {
		bucket = bucketFromStatement(ev.Statement)
	}

	category := "UNKNOWN"
	requestType := "DB_SQL"
	nameUpper := strings.ToUpper(ev.Name)
	switch {
	case cmdclass.OpClass(ev.Name) == "SESSION": // "select bucket": choosing a bucket is a session step, not a read
		category = "SESSION"
	case strings.Contains(nameUpper, "SELECT"):
		category = "DQL_SELECT"
	case strings.Contains(nameUpper, "INSERT") || strings.Contains(nameUpper, "UPDATE") ||
		strings.Contains(nameUpper, "DELETE") || strings.Contains(nameUpper, "MERGE"):
		category = "DML_MODIFY"
	case strings.Contains(nameUpper, "LOGIN") || strings.Contains(nameUpper, "LOGOUT") ||
		strings.Contains(nameUpper, "AUTHENTICATION"):
		category, requestType = "AUTH", "SESSION_CONNECT"
	case strings.Contains(nameUpper, "BUCKET") || strings.Contains(nameUpper, "INDEX"):
		category = "DDL"
	default:
		if s := strings.ToUpper(strings.TrimSpace(ev.Statement)); s != "" {
			if strings.HasPrefix(s, "SELECT") {
				category = "DQL_SELECT"
			} else if strings.HasPrefix(s, "INSERT") || strings.HasPrefix(s, "UPDATE") ||
				strings.HasPrefix(s, "DELETE") || strings.HasPrefix(s, "UPSERT") || strings.HasPrefix(s, "MERGE") {
				category = "DML_MODIFY"
			} else if strings.HasPrefix(s, "CREATE") || strings.HasPrefix(s, "DROP") || strings.HasPrefix(s, "ALTER") {
				category = "DDL"
			}
		}
		// The rest (BEGIN WORK, EXPLAIN, PREPARE, REST call, eventing "List Function"...) from the table at the time of reading.
		if category == "UNKNOWN" {
			category = keywordCategory(sqlQuery)
		}
	}

	succeeded := "1"
	errStr := ""
	if ev.Status == "" {
		// Some admin/auth events have no status field; it can be understood from the failure name
		if strings.Contains(nameUpper, "FAILURE") || strings.Contains(strings.ToUpper(ev.Description), "FAILURE") {
			succeeded = "0"
		}
	} else if ev.Status != "success" {
		succeeded = "0"
		if ev.Status != "fatal" && ev.Status != "error" {
			errStr = ev.Status
		}
	}
	if len(ev.Errors) > 0 && string(ev.Errors) != "null" {
		errStr = strings.TrimSpace(errStr + " " + string(ev.Errors))
	}

	affected := make([]string, 0)
	if bucket != "" {
		affected = append(affected, bucket)
	}

	raw.Time = ts.UTC().Format(time.RFC3339Nano)
	raw.TimeMills = strconv.FormatInt(ts.UnixMilli(), 10)
	raw.SqlTimestamp = ts.UTC().Format("2006-01-02 15:04:05.000") // text without a zone is treated as UTC; it must not depend on the server's time zone
	raw.RuleDescription = ev.Description
	raw.ClientIp = ""
	if ev.Remote != nil {
		raw.ClientIp = ev.Remote.IP
		raw.ClientPort = strconv.Itoa(ev.Remote.Port)
	}
	raw.ServerIp = ""
	if ev.Local != nil {
		raw.ServerIp = ev.Local.IP
		raw.ServerPort = strconv.Itoa(ev.Local.Port)
	}
	raw.ServerHostname = ev.Node
	raw.ServerType = "COUCHBASE"
	raw.LogSource = "COUCHBASE"
	raw.DbUser = dbUser
	raw.DbName = bucket
	raw.DbProtocol = "couchbase"
	raw.SessionId = ev.RequestID
	if raw.SessionId == "" {
		raw.SessionId = ev.SessionID
	}
	raw.RequestType = requestType
	raw.SqlQuery = truncateForQuery(sqlQuery)
	raw.Verb = ev.Name
	// Query measures (N1QL audit event metrics): resultCount is the number of results RETURNED to the client (returned_data_count; it used to be written wrongly into
	// records_affected), mutationCount is the number of modified documents (records_affected), elapsedTime/executionTime are in Go duration
	// format ("12.3ms", "1.2s", "850us") and are written to response_time in milliseconds (elapsedTime takes priority: the time the client sees).
	raw.RecordsAffected, raw.ReturnedDataCount, raw.ResponseTime = "", "", ""
	if m := ev.Metrics; m != nil {
		if m.ResultCount != nil {
			raw.ReturnedDataCount = strconv.Itoa(*m.ResultCount)
		}
		if m.MutationCount != nil {
			raw.RecordsAffected = strconv.Itoa(*m.MutationCount)
		}
		raw.ResponseTime = couchbaseDurationMs(firstNonEmpty(m.ElapsedTime, m.ExecutionTime))
	}
	raw.Succeeded = succeeded
	raw.Error = errStr
	raw.Vendor = "Couchbase"
	raw.Product = "Couchbase Server"
	raw.QueryCategory = category
	raw.AffectedTables = affected
	raw.RawPayload = line
	return true
}

// couchbaseDurationMs converts Couchbase's Go duration text ("12.3ms", "1.2s", "850us", "1m2s") to milliseconds; empty if it cannot be parsed or is negative.
func couchbaseDurationMs(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return ""
	}
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', -1, 64)
}

// filebeatSignature: a light dedup signature similar to the Guardium 24-parameter signature;
// the source (host) is deliberately excluded.
func filebeatSignature(raw RawLog) string {
	h := sha256.Sum256([]byte(strings.Join([]string{
		raw.SqlTimestamp, raw.DbUser, raw.ClientIp, raw.ServerIp,
		raw.DbName, raw.Verb, raw.SqlQuery,
	}, "|")))
	return hex.EncodeToString(h[:])
}

func parseMongoTimestamp(raw json.RawMessage) (time.Time, bool) {
	// Mongo: {"$date":"2026-09-09T22:32:35.354+03:00"}
	var wrapped struct {
		Date string `json:"$date"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Date != "" {
		return parseAuditTimestamp(wrapped.Date)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return parseAuditTimestamp(s)
	}
	return time.Time{}, false
}

func parseAuditTimestamp(s string) (time.Time, bool) {
	layouts := []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z", "2006-01-02 15:04:05.000"}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

var stmtBucketRe = regexp.MustCompile("(?i)(?:FROM|INTO|UPDATE)\\s*`?([A-Za-z0-9_.-]+)")

func bucketFromStatement(stmt string) string {
	if stmt == "" {
		return ""
	}
	m := stmtBucketRe.FindStringSubmatch(stmt)
	if len(m) < 2 {
		return ""
	}
	return strings.Trim(m[1], "`")
}

func truncateForQuery(s string) string {
	const max = 2000
	if len(s) > max {
		return s[:max] + "...[truncated]"
	}
	return s
}

func filebeatTZ(env filebeatEnvelope) string {
	if env.Event != nil {
		return env.Event.Timezone
	}
	return ""
}

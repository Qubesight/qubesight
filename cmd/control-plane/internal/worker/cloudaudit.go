// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Shared helpers that decode the REAL payload formats of cloud audit sources (Azure Event Hubs, AWS Kinesis).
//
// Producers write these payloads in their own schemas, not with our field names, and carry numbers as JSON numbers
// (e.g. `session_id: 55`, `affected_rows: 3` in Azure SQL auditing). So decoding is done over a generic `map[string]any`
// (numbers stay `json.Number`) and values are converted to text and put into the RawLog; a "number in a string field" error must not
// silently send a record to quarantine.

// maxInflatedRecordBytes: upper bound for the inflated size of a compressed record (gzip bomb protection).
const maxInflatedRecordBytes = 32 << 20

// inflateIfGzip inflates the data if it is gzip (CloudWatch Logs subscriptions write to Kinesis gzip-compressed); otherwise returns it unchanged.
func inflateIfGzip(data []byte) ([]byte, error) {
	if len(data) < 2 || data[0] != 0x1f || data[1] != 0x8b {
		return data, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxInflatedRecordBytes+1))
	if err != nil {
		return nil, err
	}
	if len(out) > maxInflatedRecordBytes {
		return nil, errors.New("açılmış kayıt boyut sınırını aşıyor")
	}
	return out, nil
}

// undecodablePayloadNote turns an undecodable binary payload into a readable trace in the quarantine queue (instead of raw bytes).
func undecodablePayloadNote(reason string, data []byte) string {
	head := data
	if len(head) > 256 {
		head = head[:256]
	}
	return fmt.Sprintf("[%s] %d bayt, ilk baytlar (base64): %s", reason, len(data), base64.StdEncoding.EncodeToString(head))
}

// decodeLooseJSON reads a single JSON value with numbers as json.Number; returns an error if there is a second consecutive value or garbage.
func decodeLooseJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("JSON değerinden sonra ek veri var")
	}
	return v, nil
}

// looseString converts a JSON value to text in a form suitable for the RawLog's text field.
func looseString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case map[string]any, []any:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	default:
		return fmt.Sprint(x)
	}
}

// rawLogStringFields: JSON key of the RawLog (lowercase) -> field order. Only the text fields a producer can supply.
var rawLogStringFields = func() map[string]int {
	m := map[string]int{}
	t := reflect.TypeOf(RawLog{})
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Type.Kind() != reflect.String {
			continue
		}
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		m[strings.ToLower(tag)] = i
	}
	return m
}()

// rawLogFromObject converts a JSON object written with QubeSight standard field names (db_user, sql_query, ...) into a RawLog.
// Like encoding/json it is case-insensitive in keys; but number/bool values are not counted as errors, they are converted to text.
func rawLogFromObject(obj map[string]any) RawLog {
	var raw RawLog
	rv := reflect.ValueOf(&raw).Elem()
	for k, v := range obj {
		if idx, ok := rawLogStringFields[strings.ToLower(k)]; ok {
			if s := looseString(v); s != "" {
				rv.Field(idx).SetString(s)
			}
		}
	}
	return raw
}

// ---- Azure SQL denetim (SQLSecurityAuditEvents) ----

// Azure SQL audit records arrive in Event Hub in the Azure Monitor "records" envelope; the fields can be inside `properties` or (in the Log
// Analytics/AzureDiagnostics flattening) at the top level, with a type suffix (_s text, _d number, _t time, _g GUID).
// The field names in Microsoft's "SQL Database audit log format" document are the basis:
// https://learn.microsoft.com/azure/azure-sql/database/audit-log-format

// azureProps merges the record's top-level keys with those inside `properties` (properties wins).
func azureProps(obj map[string]any) map[string]any {
	p := make(map[string]any, len(obj)+8)
	for k, v := range obj {
		p[k] = v
	}
	if inner, ok := obj["properties"].(map[string]any); ok {
		for k, v := range inner {
			p[k] = v
		}
	}
	return p
}

// azureField tries the candidates (plain name and _s/_d/_t suffix) in order; returns the first non-empty value as text.
func azureField(p map[string]any, names ...string) string {
	for _, n := range names {
		for _, suffix := range []string{"", "_s", "_d", "_t", "_g"} {
			if v, ok := p[n+suffix]; ok {
				if s := strings.TrimSpace(looseString(v)); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

// looksLikeAzureSQLAudit: does the record look like an Azure SQL audit record?
func looksLikeAzureSQLAudit(obj map[string]any) bool {
	if c := strings.ToLower(looseString(obj["category"])); strings.Contains(c, "sqlsecurityauditevents") || strings.Contains(c, "sqlauditevents") {
		return true
	}
	if strings.EqualFold(looseString(obj["operationName"]), "AuditEvent") {
		return true
	}
	p := azureProps(obj)
	hits := 0
	for _, n := range []string{"action_id", "server_principal_name", "database_name", "statement", "audit_schema_version", "session_server_principal_name"} {
		for _, suffix := range []string{"", "_s", "_d"} {
			if _, ok := p[n+suffix]; ok {
				hits++
				break
			}
		}
	}
	return hits >= 2
}

// azureAuthActions: login/authentication actions (SQL Server audit action IDs) -> success status.
var azureAuthActions = map[string]bool{"LGIS": true, "LGIF": false, "DAGS": true, "DAGF": false}

// normalizeBool converts the producer's true/false value (true/1/yes/success...) into the Guardium rule's TRUE/FALSE; "" if unknown.
func normalizeBool(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "y", "success", "succeeded", "ok":
		return "TRUE"
	case "false", "0", "no", "n", "fail", "failed", "failure":
		return "FALSE"
	}
	return ""
}

// sqlFirstWordUpper: the first word of the SQL text (comments removed), uppercase.
func sqlFirstWordUpper(sql string) string {
	s := strings.TrimSpace(stripSQLComments(sql))
	end := 0
	for end < len(s) {
		c := s[end]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' {
			end++
			continue
		}
		break
	}
	return strings.ToUpper(s[:end])
}

// knownOpVerbs: words counted as an operation verb for dashboards and policies.
var knownOpVerbs = map[string]bool{
	"SELECT": true, "WITH": true, "INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true, "TRUNCATE": true,
	"CREATE": true, "ALTER": true, "DROP": true, "RENAME": true, "GRANT": true, "REVOKE": true, "DENY": true,
	"EXEC": true, "EXECUTE": true, "CALL": true, "REPLACE": true, "SHOW": true, "DESCRIBE": true, "EXPLAIN": true, "COPY": true, "LOAD": true,
}

// pickVerb: picks the operation verb. If the action name is already an operation verb (SELECT, INSERT...) that one; otherwise (like BATCH COMPLETED) the first
// word of the SQL; if neither, the action name.
func pickVerb(action, sql string) string {
	a := strings.ToUpper(strings.TrimSpace(action))
	if first := strings.Fields(a); len(first) > 0 && knownOpVerbs[first[0]] {
		return a
	}
	if w := sqlFirstWordUpper(sql); knownOpVerbs[w] {
		return w
	}
	return a
}

// normalizeEventTime converts the producer's time text (UTC) to the "2006-01-02 15:04:05.000" format; if it cannot be decoded it is left as is
// (flushBatch quarantines the invalid time as an explicit error; time.Now() is never silently assigned).
func normalizeEventTime(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if t, err := parseEventTimestamp(&RawLog{SqlTimestamp: s}); err == nil {
		return t.Format("2006-01-02 15:04:05.000")
	}
	return s
}

// applyAzureSQLAudit maps an Azure SQL audit record to RawLog fields (it does not touch fields that are already filled in the RawLog).
func applyAzureSQLAudit(raw *RawLog, obj map[string]any) {
	p := azureProps(obj)
	setIfEmpty := func(dst *string, val string) {
		if *dst == "" && val != "" {
			*dst = val
		}
	}
	statement := azureField(p, "statement")
	setIfEmpty(&raw.SqlQuery, statement)
	setIfEmpty(&raw.DbName, azureField(p, "database_name"))
	setIfEmpty(&raw.DbUser, azureField(p, "server_principal_name", "session_server_principal_name", "database_principal_name"))
	setIfEmpty(&raw.CurrentDbUser, azureField(p, "database_principal_name"))
	setIfEmpty(&raw.ClientIp, azureField(p, "client_ip"))
	setIfEmpty(&raw.ClientHostname, azureField(p, "host_name"))
	app := azureField(p, "application_name")
	setIfEmpty(&raw.SourceProgram, app) // ingest policy "source_program" criterion
	raw.azureNative = true
	setIfEmpty(&raw.Program, app)
	setIfEmpty(&raw.ServerHostname, firstNonEmpty(azureField(p, "server_instance_name"), azureField(p, "LogicalServerName")))
	setIfEmpty(&raw.SessionId, azureField(p, "session_id"))
	setIfEmpty(&raw.RecordsAffected, azureField(p, "affected_rows"))
	setIfEmpty(&raw.ReturnedDataCount, azureField(p, "response_rows"))
	setIfEmpty(&raw.ResponseTime, azureField(p, "duration_milliseconds"))
	if schema, object := azureField(p, "schema_name"), azureField(p, "object_name"); object != "" && object != "0" {
		if schema != "" {
			object = schema + "." + object
		}
		setIfEmpty(&raw.Objects, object)
	}
	setIfEmpty(&raw.ObjectType, azureField(p, "class_type_desc", "securable_class_type"))
	// Identity fields that the producer (agent, Stream Analytics, Logstash...) can also put into `properties` with QubeSight field names.
	setIfEmpty(&raw.ServerIp, azureField(p, "server_ip"))
	setIfEmpty(&raw.ServerPort, azureField(p, "server_port"))
	setIfEmpty(&raw.ClientPort, azureField(p, "client_port"))
	setIfEmpty(&raw.OsUser, azureField(p, "os_user"))
	setIfEmpty(&raw.ServiceName, azureField(p, "service_name"))

	// Time: the moment the event fired (event_time); if absent, the record's time (time). Both are UTC.
	if raw.SqlTimestamp == "" {
		raw.SqlTimestamp = normalizeEventTime(firstNonEmpty(azureField(p, "event_time"), azureField(p, "time"), azureField(p, "TimeGenerated")))
	}

	actionID := strings.ToUpper(azureField(p, "action_id"))
	actionName := azureField(p, "action_name")
	if actionName == "" {
		actionName = actionID
	}
	setIfEmpty(&raw.RuleDescription, actionName)

	// Success: the producer's "succeeded" field; for login actions the action ID also says it.
	if raw.Succeeded == "" {
		raw.Succeeded = normalizeBool(azureField(p, "succeeded"))
		if ok, isAuth := azureAuthActions[actionID]; isAuth && raw.Succeeded == "" {
			raw.Succeeded = map[bool]string{true: "TRUE", false: "FALSE"}[ok]
		}
	}
	if _, isAuth := azureAuthActions[actionID]; isAuth || strings.Contains(strings.ToUpper(actionName), "AUTHENTICATION") || strings.Contains(strings.ToUpper(actionName), "LOGIN") {
		if raw.RequestType == "" {
			raw.RequestType = "SESSION_CONNECT" // the session/failed-login counts on dashboards rely on this
		}
		if raw.QueryCategory == "" {
			raw.QueryCategory = "AUTH" // no SQL: do not produce an AST parse error
		}
	}
	// Session close (LGO / LOGOUT): arrives only if LOGOUT_GROUP (DATABASE_LOGOUT_GROUP) is enabled in the audit policy. session_end = event time;
	// if duration_milliseconds is filled it is the session duration (not the statement duration): it is converted to session_start and not written to response_time.
	if actionID == "LGO" || strings.EqualFold(strings.TrimSpace(actionName), "LOGOUT") {
		if raw.RequestType == "" || raw.RequestType == "SESSION_DISCONNECT" {
			raw.RequestType, raw.QueryCategory, raw.Verb, raw.Succeeded = "SESSION_DISCONNECT", "AUTH", "DISCONNECT", ""
			raw.SessionEnd = raw.SqlTimestamp
			if ms, err := strconv.ParseFloat(strings.TrimSpace(raw.ResponseTime), 64); err == nil && ms > 0 {
				if end, err := time.Parse("2006-01-02 15:04:05.000", raw.SqlTimestamp); err == nil {
					raw.SessionStart = end.Add(-time.Duration(ms * float64(time.Millisecond))).Format("2006-01-02 15:04:05.000")
				}
			}
			raw.ResponseTime = ""
		}
	}
	if raw.Verb == "" {
		raw.Verb = pickVerb(actionName, statement)
	}
	if raw.Succeeded == "FALSE" && raw.Error == "" && raw.RequestType == "SESSION_CONNECT" {
		raw.Error = actionName
	}

	setIfEmpty(&raw.ServerType, "AZURE SQL")
	setIfEmpty(&raw.Vendor, "Microsoft")
	setIfEmpty(&raw.Product, azureSQLProduct(obj)) // Managed Instance and Synapse use the same schema
	setIfEmpty(&raw.ServerHostname, azureResourceName(obj))
	setIfEmpty(&raw.DbProtocol, "tds")
}

// recordToRawLog converts a single JSON object (QubeSight field names and/or the Azure SQL audit schema) into a RawLog.
func recordToRawLog(obj map[string]any) (RawLog, bool) {
	raw := rawLogFromObject(obj)
	if looksLikeAzureSQLAudit(obj) {
		applyAzureSQLAudit(&raw, obj)
		if raw.RawPayload == "" {
			if b, err := json.Marshal(obj); err == nil {
				raw.RawPayload = string(b)
			}
		}
	}
	if !isValidRawLog(&raw) {
		return RawLog{}, false
	}
	raw.IsParsed = true
	return raw, true
}

// invalidRecord returns a record that cannot be decoded with IsParsed=false: flushBatch quarantines it with an explicit reason (it is not dropped silently).
func invalidRecord(v any, reason string) RawLog {
	payload, err := json.Marshal(v)
	if err != nil {
		payload = []byte(fmt.Sprint(v))
	}
	return RawLog{IsParsed: false, Error: reason, RawPayload: string(payload)}
}

// recordsToRawLogs converts record objects into RawLogs. Valid records return with IsParsed=true, invalid ones with IsParsed=false (quarantine);
// if there are no records at all, ok=false.
func recordsToRawLogs(objs []any) ([]RawLog, bool) {
	out := make([]RawLog, 0, len(objs))
	for _, o := range objs {
		m, ok := o.(map[string]any)
		if !ok {
			out = append(out, invalidRecord(o, "kayıt bir JSON nesnesi değil"))
			continue
		}
		// Azure Database for PostgreSQL / MySQL flexible server (diagnostic setting -> Event Hub; azuredb.go).
		if looksLikeAzurePostgresLog(m) {
			switch raw, res := parseAzurePostgresLog(m); res {
			case azurePgParsed:
				out = append(out, raw)
			case azurePgSkip:
				// Non-audit server log (checkpoint, autovacuum, connection received...): not an event; it is not written, it is counted (Pipeline -> Flow).
				countDrop(DropKindBuiltin, "azure_postgres_server_log", 1)
				out = append(out, RawLog{Ignored: true, IsParsed: true, LogSource: "azure:postgresql"})
			default:
				out = append(out, invalidRecord(m, "Azure PostgreSQL günlük satırı tanınmadı (log_line_prefix önerilen biçimde değil ya da belirsiz)"))
			}
			continue
		}
		if looksLikeAzureCosmosNoSQL(m) {
			if raw, ok := parseAzureCosmosNoSQL(m); ok {
				out = append(out, raw)
			} else {
				out = append(out, invalidRecord(m, "Azure Cosmos DB NoSQL kaydında işlem ya da sorgu yok"))
			}
			continue
		}
		if looksLikeAzureCosmosMongo(m) {
			if raw, ok := parseAzureCosmosMongo(m); ok {
				out = append(out, raw)
			} else {
				out = append(out, invalidRecord(m, "Azure Cosmos DB MongoRequests kaydında işlem ya da veritabanı yok"))
			}
			continue
		}
		if looksLikeAzureMySQLSlow(m) {
			// MySqlSlowLogs: not an event, a statement measurement (S4; flushBatch separates it).
			if raw, ok := parseAzureMySQLSlow(m); ok {
				if b, err := json.Marshal(m); err == nil {
					raw.RawPayload = string(b)
				}
				out = append(out, raw)
			} else {
				out = append(out, invalidRecord(m, "Azure MySQL yavaş sorgu kaydında süre (query_time) yok"))
			}
			continue
		}
		if looksLikeAzureMySQLAudit(m) {
			if raw, ok := parseAzureMySQLAudit(m); ok {
				out = append(out, raw)
			} else {
				out = append(out, invalidRecord(m, "Azure MySQL denetim kaydında kullanıcı, veritabanı, istemci ya da SQL yok"))
			}
			continue
		}
		if raw, ok := recordToRawLog(m); ok {
			out = append(out, raw)
			continue
		}
		out = append(out, invalidRecord(m, "uyumsuz veya boş aktivite kaydı (kullanıcı, veritabanı, istemci veya SQL alanı yok)"))
	}
	mergeAzureMySQLBatch(out)
	mergeAzureCosmosBatch(out)
	return out, len(out) > 0
}

// cloudWatchEventTime converts the time of a CloudWatch log event (epoch ms, UTC) to the RawLog time format.
func cloudWatchEventTime(v any) string {
	var ms int64
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return ""
		}
		ms = n
	case float64:
		ms = int64(x)
	default:
		return ""
	}
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04:05.000")
}

// sqlVerbFallback: if the source gave no verb (the Guardium LEEF/syslog template has no %%Verb), the verb of a SQL event is, as on the cloud paths, the first word of the SQL
// text (only known operation verbs: knownOpVerbs). It only fills the written verb column; the event ID (log_id,
// signature_hash) was computed beforehand from RawLog.Verb, so it does not change (live/archive matching and deduplication on resend are not broken).
// 2.0.107: in the lab "SQL Verb" was empty on syslog/LEEF lines; "who ran GRANT" and the verb filters found 0 events.
func sqlVerbFallback(verb, requestType, sql string) string {
	if strings.TrimSpace(verb) != "" || requestType != "DB_SQL" {
		return verb
	}
	if w := sqlFirstWordUpper(sql); knownOpVerbs[w] {
		return w
	}
	return verb
}

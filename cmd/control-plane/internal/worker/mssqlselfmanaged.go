// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Microsoft SQL Server running on its own server (self-managed): SQL Server Audit writes to a binary .sqlaudit file or to the Windows event log,
// it cannot write text/syslog. Two transports are supported; both use the Azure SQL audit schema (applyAzureSQLAudit) but the event is NOT from Azure:
//   - Export job (tools/audit-export/mssql): sys.fn_get_audit_file rows are appended to a file as JSON lines, Filebeat carries them to Kafka.
//     The keys are the function's column names (event_time, sequence_number, action_id, succeeded, ...; in addition file_name + audit_file_offset).
//   - Winlogbeat: the text of event 33205 in the Application/Security log ("audit_schema_version:1\nevent_time:...\nsequence_number:...\naction_id:LGIF ...",
//     one key:value per line; the statement may be multi-line). Implemented from the documented format; not run on a real Windows server.
// The event time is the event_time inside the record and in SQL Server it is ALWAYS UTC (no zone inference is needed). The server identity is the record's server_instance_name,
// otherwise the Filebeat/Winlogbeat host.name. Product: vendor Microsoft, product SQL Server, ServerType "MS SQL SERVER"; azureNative/awsRDSNative are OFF
// (the Azure-specific built-in ignore rules do not apply to these events).

// mssqlIDKeys: the mandatory keys for recognising an export row (all are sys.fn_get_audit_file columns).
func looksLikeMSSQLExport(sniff map[string]json.RawMessage) bool {
	has := func(k string) bool { _, ok := sniff[k]; return ok }
	for _, k := range []string{"action_id", "event_time", "sequence_number", "server_principal_name"} {
		if !has(k) {
			return false
		}
	}
	if !has("audit_file_offset") && !has("file_name") && !has("server_instance_name") {
		return false
	}
	// Not an Azure diagnostic record / other engines.
	for _, k := range []string{"category", "operationName", "atype", "real_userid", "resourceId"} {
		if has(k) {
			return false
		}
	}
	return true
}

// mssqlActionNames: action ID -> name from sys.dm_audit_actions (SQL Server 2022). The export job also supplies action_name itself; this table is for the Winlogbeat
// text (which contains only action_id) and rows without action_name.
var mssqlActionNames = map[string]string{}

func init() {
	for _, kv := range strings.Split(mssqlActionTable, "\n") {
		if i := strings.IndexByte(kv, '='); i > 0 {
			mssqlActionNames[kv[:i]] = kv[i+1:]
		}
	}
}

// mssqlTime: "2026-11-26 15:25:10.1234567" / "2026-11-26T15:25:10.1234567" (UTC) -> "2006-01-02 15:04:05.000".
var mssqlTimeRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?Z?$`)

func mssqlEventTime(s string) (string, bool) {
	m := mssqlTimeRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	frac := (m[3] + "000")[:3]
	return m[1] + " " + m[2] + "." + frac, true
}

var (
	mssqlErrorTag = regexp.MustCompile(`<error>(0[xX][0-9a-fA-F]+|\d+)</error>`)
	mssqlStateTag = regexp.MustCompile(`<state>(\d+)</state>`)
	mssqlAddress  = regexp.MustCompile(`(?i)<(?:client_ip|address)>([^<]*)</(?:client_ip|address)>`)
)

// mssqlKind: the outcome of an audit row.
type mssqlKind int

const (
	mssqlUnknown mssqlKind = iota // not recognised (queue)
	mssqlEvent                    // olay (raw dolu)
	mssqlSkip                     // the implicit second row SQL Server writes for the same statement: not written, counted (mssql_implicit_row)
	mssqlPart                     // continuation row of a statement exceeding 4000 characters (sequence_number > 1): not written, counted (mssql_statement_part)
)

const (
	mssqlDropImplicit = "mssql_implicit_row"
	mssqlDropPart     = "mssql_statement_part"
)

// mssqlImplicit: implicit rows that SQL Server writes next to the MAIN row for one statement (verified on a real engine, 2022 CU28):
//   - UPDATE/DELETE/MERGE statement: the write row (UP/DL/IN) + one SL row at the same time with the same statement text for the implicit read in WHERE/FROM.
//   - CREATE statement: the object row (CR) + an implicit ALTER (AL, class_type SC) row on the schema.
//
// These are the second record of the same action; the second is not written so that it does not double the event count. Limit: in a specification that audits only SELECT (no UPDATE/DELETE)
// the single record of an UPDATE/DELETE statement is the SL row and that is not written either; the default specification contains both.
func mssqlImplicit(actionID, classType, statement string) bool {
	w := sqlFirstWordUpper(statement)
	switch actionID {
	case "SL":
		return w == "UPDATE" || w == "DELETE" || w == "MERGE"
	case "AL":
		return classType == "SC" && w == "CREATE"
	}
	return false
}

// mapMSSQLProps: common mapping (export JSON and Winlogbeat text). The obj keys are fn_get_audit_file column names.
func mapMSSQLProps(obj map[string]any, host string, raw *RawLog, winlog bool) mssqlKind {
	ts, ok := mssqlEventTime(looseString(obj["event_time"]))
	if !ok {
		return mssqlUnknown
	}
	// fn_get_audit_file pads the action_id/class_type columns with spaces ("SL  ", "U "): trim.
	actionID := strings.ToUpper(strings.TrimSpace(looseString(obj["action_id"])))
	if actionID == "" {
		return mssqlUnknown
	}
	classType := strings.ToUpper(strings.TrimSpace(looseString(obj["class_type"])))
	obj["action_id"], obj["class_type"] = actionID, classType
	if _, has := obj["action_name"]; !has {
		if n, ok := mssqlActionNames[actionID]; ok {
			obj["action_name"] = n
		}
	}
	statement := looseString(obj["statement"])
	// SQL Server splits a statement longer than 4000 characters into multiple rows (same sequence_group_id; sequence_number 1, 2, 3...). The export job joins them
	// into a single row; in Winlogbeat each part is a separate event: continuation parts are not written, the first part is marked "truncated".
	if n, err := strconv.Atoi(strings.TrimSpace(looseString(obj["sequence_number"]))); err == nil && n > 1 {
		return mssqlPart
	}
	if mssqlImplicit(actionID, classType, statement) {
		return mssqlSkip
	}
	_, isAuth := azureAuthActions[actionID]
	if isAuth || actionID == "LGO" {
		// In session events "statement" is the connection's SET sequence or (LGIF) the error message: it is not SQL.
		obj["statement"] = ""
	}
	raw.SqlTimestamp = ts
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "MS SQL SERVER", "Microsoft", "SQL Server", "tds"
	raw.ServerHostname = firstNonEmpty(strings.TrimSpace(looseString(obj["server_instance_name"])), host)
	applyAzureSQLAudit(raw, obj)
	raw.azureNative = false // the Azure-specific built-in ignore rules do not apply to a self-managed event
	if raw.RequestType == "" {
		raw.RequestType = "DB_SQL"
	}
	// The action names ADD MEMBER / DROP MEMBER are not statement verbs (the statement is "ALTER ROLE ... ADD MEMBER ..."): both are written with the statement's verb (ALTER).
	if (actionID == "APRL" || actionID == "DPRL") && knownOpVerbs[sqlFirstWordUpper(statement)] {
		raw.Verb = sqlFirstWordUpper(statement)
	}
	// Failed login: the error number/state is in additional_information (<error>0x00004818</error> = 18456), the reason text in statement.
	info := looseString(obj["additional_information"])
	if raw.Succeeded == "FALSE" {
		var parts []string
		if m := mssqlErrorTag.FindStringSubmatch(info); m != nil {
			n := m[1]
			if strings.HasPrefix(strings.ToLower(n), "0x") {
				if v, err := strconv.ParseInt(n[2:], 16, 64); err == nil {
					n = strconv.FormatInt(v, 10)
				}
			}
			if n != "0" {
				parts = append(parts, "Msg "+n)
			}
		}
		if m := mssqlStateTag.FindStringSubmatch(info); m != nil {
			parts = append(parts, "State "+m[1])
		}
		reason := ""
		if isAuth {
			reason = strings.TrimSpace(statement)
		}
		if reason != "" {
			parts = append(parts, reason)
		}
		if len(parts) > 0 {
			raw.Error = strings.Join(parts, ", ")
		} else {
			raw.Error = "audited action failed (succeeded=false): " + firstNonEmpty(looseString(obj["action_name"]), actionID)
		}
	}
	if raw.ClientIp == "" {
		if m := mssqlAddress.FindStringSubmatch(info); m != nil && isIPLiteral(strings.TrimSpace(m[1])) {
			raw.ClientIp = strings.TrimSpace(m[1])
		}
	}
	extra := map[string]string{"action_id": actionID}
	if winlog && len([]rune(statement)) >= 4000 {
		extra["qs_statement_truncated"] = "true"
	}
	if classType != "" {
		extra["class_type"] = classType
	}
	if t := strings.TrimSpace(looseString(obj["target_server_principal_name"])); t != "" {
		extra["target_server_principal"] = t
	}
	if t := strings.TrimSpace(looseString(obj["target_database_principal_name"])); t != "" {
		extra["target_database_principal"] = t
	}
	if b, err := json.Marshal(extra); err == nil {
		raw.AdditionalInfo = string(b)
	}
	// Stable identity: if the same row is resent the same signature (time 100 ns, sequence no, action, session, object, file position).
	h := sha256.Sum256([]byte(strings.Join([]string{looseString(obj["event_time"]), looseString(obj["sequence_number"]), actionID, looseString(obj["session_id"]),
		looseString(obj["database_name"]), looseString(obj["schema_name"]), looseString(obj["object_name"]), looseString(obj["file_name"]),
		looseString(obj["audit_file_offset"]), host, raw.SqlQuery}, "|")))
	raw.Signature = hex.EncodeToString(h[:])
	if !winlog { // export row: its own keys become the identity (an overlapping resend is one event); Winlogbeat: the source position (record_id)
		raw.SequenceOrOffset = "mssql:" + raw.Signature
		if ord := strings.TrimSpace(looseString(obj["qs_row_ordinal"])); ord != "" {
			// E1: the identity comes only from the position of the audit record (server + file + block offset + time + sequence no + index in the block); not from content.
			// SQL Server writes exactly identical rows written at the same time with the same time/offset/sequence no: only the index in the block that the job supplies tells them apart.
			raw.SequenceOrOffset = stableRowID("mssql", host, looseString(obj["file_name"]), looseString(obj["audit_file_offset"]),
				looseString(obj["event_time"]), looseString(obj["sequence_number"]), ord)
		}
	}
	return mssqlEvent
}

// mapMSSQLExport: the export job's JSON row -> RawLog.
func mapMSSQLExport(line, host string, raw *RawLog) mssqlKind {
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return mssqlUnknown
	}
	k := mapMSSQLProps(obj, host, raw, false)
	if k == mssqlEvent {
		raw.RawPayload = line
	}
	return k
}

// mssqlWinKeys: key names in the 33205 message (documented order). Multi-line values (statement, additional_information) continue until the next
// known key.
var mssqlWinKeys = map[string]bool{
	"audit_schema_version": true, "event_time": true, "sequence_number": true, "action_id": true, "succeeded": true, "permission_bitmask": true,
	"is_column_permission": true, "session_id": true, "server_principal_id": true, "database_principal_id": true, "target_server_principal_id": true,
	"target_database_principal_id": true, "object_id": true, "user_defined_event_id": true, "transaction_id": true, "class_type": true,
	"duration_milliseconds": true, "response_rows": true, "affected_rows": true, "client_ip": true, "permission_bitmask_x": true,
	"session_server_principal_name": true, "server_principal_name": true, "server_principal_sid": true, "database_principal_name": true,
	"target_server_principal_name": true, "target_server_principal_sid": true, "target_database_principal_name": true,
	"server_instance_name": true, "database_name": true, "schema_name": true, "object_name": true, "statement": true,
	"additional_information": true, "user_defined_information": true, "application_name": true, "host_name": true, "data_sensitivity_information": true,
	"connection_id": true, "client_tls_version": true, "client_tls_version_name": true, "audit_file_offset": true, "file_name": true,
	"sequence_group_id": true, "database_transaction_id": true, "event_id": true,
	// SQL Server 2022 (real Windows record, 2.0.115): without these a value ran on into the next key (host_name = "client-host\nsession_context:")
	"session_context": true, "ledger_start_sequence_number": true, "external_policy_permissions_checked": true,
}

// parseMSSQLWinText: converts the Windows 33205 message text into a key/value map. The expected first key must be audit_schema_version or event_time
// (an "Audit event:" header may precede it); unrecognised text returns false.
func parseMSSQLWinText(msg string) (map[string]any, bool) {
	msg = strings.ReplaceAll(strings.ReplaceAll(msg, "\r\n", "\n"), "\r", "\n")
	msg = strings.TrimSpace(msg)
	msg = strings.TrimSpace(strings.TrimPrefix(msg, "Audit event:"))
	if !strings.HasPrefix(msg, "audit_schema_version:") && !strings.HasPrefix(msg, "event_time:") {
		return nil, false
	}
	obj := map[string]any{}
	cur := ""
	for _, ln := range strings.Split(msg, "\n") {
		if i := strings.IndexByte(ln, ':'); i > 0 && mssqlWinKeys[ln[:i]] {
			cur = ln[:i]
			obj[cur] = strings.TrimSpace(ln[i+1:])
			continue
		}
		if cur != "" { // continuation of a multi-line value
			obj[cur] = looseString(obj[cur]) + "\n" + ln
		}
	}
	for k, v := range obj {
		obj[k] = strings.TrimRight(looseString(v), " \n")
	}
	for _, k := range []string{"event_time", "action_id", "sequence_number"} {
		if looseString(obj[k]) == "" {
			return nil, false
		}
	}
	return obj, true
}

// mapMSSQLWinlog: the 33205 event in a Winlogbeat envelope -> RawLog. mssqlUnknown: the text is not in the 33205 format.
func mapMSSQLWinlog(msg, host string, raw *RawLog) mssqlKind {
	obj, ok := parseMSSQLWinText(msg)
	if !ok {
		return mssqlUnknown
	}
	k := mapMSSQLProps(obj, host, raw, true)
	if k == mssqlEvent {
		raw.RawPayload = msg
	}
	return k
}

// mssqlWinlogInfo: the winlog object in the Winlogbeat envelope (only the needed fields).
type mssqlWinlogInfo struct {
	EventID      json.Number    `json:"event_id"`
	Channel      string         `json:"channel"`
	ProviderName string         `json:"provider_name"`
	ComputerName string         `json:"computer_name"`
	EventData    map[string]any `json:"event_data"`
}

// isWinlogbeatEnvelope: is the envelope from Winlogbeat (the same gate as the Filebeat envelope, a separate marker).
func isWinlogbeatEnvelope(env filebeatEnvelope) bool {
	return (env.Metadata != nil && env.Metadata.Beat == "winlogbeat") || (env.Agent != nil && env.Agent.Type == "winlogbeat")
}

// mssqlFinish: applies the Filebeat/Winlogbeat transport fields to the self-managed SQL Server event.
func mssqlFinish(ev *RawLog, base RawLog, source string) {
	ev.ReceivedAt, ev.SenderIp, ev.LogSource, ev.Source = base.ReceivedAt, base.SenderIp, source, source
	ev.AffectedTables = base.AffectedTables
	ev.IsParsed = true
}

// mssqlExportEvent: decodes if the Filebeat row is the export job's JSON (looksLikeMSSQLExport); the second return is "handled".
func mssqlExportEvent(inner, host, source string, base RawLog) (RawLog, bool) {
	var ev RawLog
	switch k := mapMSSQLExport(inner, host, &ev); k {
	case mssqlEvent:
		mssqlFinish(&ev, base, source)
		return ev, true
	case mssqlSkip, mssqlPart:
		countDrop(DropKindBuiltin, mssqlDropFor(k), 1)
		base.Ignored, base.IsParsed = true, true
		return base, true
	}
	return base, false
}

// mssqlWinlogEvent: handles the Winlogbeat envelope. Windows events other than 33205 are not events (server log: not written, counted); if the 33205 text
// cannot be parsed it stays raw (visible in the queue).
func mssqlWinlogEvent(env filebeatEnvelope, winlog json.RawMessage, host, source string, base RawLog) (RawLog, bool) {
	if !isWinlogbeatEnvelope(env) {
		return base, false
	}
	var wl mssqlWinlogInfo
	_ = json.Unmarshal(winlog, &wl)
	if id := wl.EventID.String(); id != "" && id != "33205" {
		countDrop(DropKindBuiltin, "mssql_server_log", 1)
		base.Ignored, base.IsParsed = true, true
		return base, true
	}
	msg := env.Message
	if p, ok := wl.EventData["param1"]; ok && !strings.Contains(msg, "action_id:") {
		msg = looseString(p)
	}
	if h := strings.TrimSpace(wl.ComputerName); h != "" && host == "" {
		host = h
	}
	var ev RawLog
	switch k := mapMSSQLWinlog(msg, host, &ev); k {
	case mssqlEvent:
		mssqlFinish(&ev, base, source)
		ev.RawPayload = env.Message
		return ev, true
	case mssqlSkip, mssqlPart:
		countDrop(DropKindBuiltin, mssqlDropFor(k), 1)
		base.Ignored, base.IsParsed = true, true
		return base, true
	}
	return base, true // a Winlogbeat envelope but not 33205 text: not counted as another engine's line, stays raw
}

func mssqlDropFor(k mssqlKind) string {
	if k == mssqlPart {
		return mssqlDropPart
	}
	return mssqlDropImplicit
}

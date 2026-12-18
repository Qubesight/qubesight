// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/csv"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// AWS RDS/Aurora audit logs go to CloudWatch Logs NOT as JSON but as the engine's own plain-text lines:
//   - RDS/Aurora MySQL and MariaDB: MariaDB Audit Plugin line
//     <timestamp>,<serverhost>,<username>,<host>[:<port>],<connectionid>,<queryid>,<operation>,<database>,<object>,<retcode>
//     (https://mariadb.com/kb/en/mariadb-audit-plugin-log-format/)
//   - RDS/Aurora PostgreSQL: pgaudit line, with RDS's default log_line_prefix (%t:%r:%u@%d:[%p]:)
//     2019-06-25 19:21:35 UTC:192.0.2.7(39330):user@db:[21638]:LOG:  AUDIT: SESSION,2,1,READ,SELECT,,,select 1;,<not logged>
//     (https://github.com/pgaudit/pgaudit)
// When these lines are recognised they are parsed into a RawLog; unrecognised ones go to the quarantine queue as raw lines as before.

var (
	mariaAuditPrefix = regexp.MustCompile(`^\d{8} \d{2}:\d{2}:\d{2},`)
	mariaRetcode     = regexp.MustCompile(`^-?\d*$`)
	mariaExtraField  = regexp.MustCompile(`^[A-Za-z0-9_]*$`)
	mariaOp          = regexp.MustCompile(`^[A-Z_]+$`)
	// pgaudit line prefix %t:%r: - time and remote end (fields the server writes; the client cannot choose): "[local]", "host(port)"
	// (IPv4/IPv6/name) or empty (background process). The %u@%d that follows is the name and database in the CLIENT's startup packet (see pgAuditIdent).
	pgAuditHead = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? [A-Za-z0-9+\-]+):(\[local\]|[0-9A-Za-z.\-_:%]+\(\d+\)|[0-9A-Za-z.\-_%]*):`)
	// pgAuditMark is the form of the real prefix end: ":[%p]:" + level + ":" + space. PostgreSQL writes every line as "prefix" + "LEVEL:  ";
	// the level is not looked at, because if lc_messages is localised it can be a text that is not ASCII uppercase such as "ÖLÜMCÜL (FATAL)" (it contains no ':' or line
	// end). The form is generous for counting: even forged markers are counted.
	pgAuditMark = regexp.MustCompile(`^:\[\d+\]:[^:\n]{1,64}:[ \t]`)
	// pgAuditMsgHead says (without reading the body) whether the message after the marker is a pgaudit record.
	pgAuditMsgHead = regexp.MustCompile(`^:\[\d{1,10}\]:(?:LOG|INFO|NOTICE|WARNING|DEBUG[1-5]):[ \t]+AUDIT: `)
	pgAuditMsg     = regexp.MustCompile(`(?s)^:\[(\d{1,10})\]:(LOG|INFO|NOTICE|WARNING|DEBUG[1-5]):[ \t]+AUDIT: (.*)$`)
	pgAuditIdent   = regexp.MustCompile(`^([^:@\s]*)@([^:\s]*)$`)
	// pgDefaultHead: PostgreSQL's default log_line_prefix ("%m [%p] "): lines written at RDS/Aurora startup before the RDS prefix is loaded.
	pgDefaultHead = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? [A-Za-z0-9+\-]+) \[(\d{1,10})\] ([A-Z]+[0-9]?):[ \t]+`)
	// A bare pgaudit message without a prefix ("AUDIT: ..." or "LOG:  AUDIT: ...") is accepted only at the START of the text: an "AUDIT: SESSION," that occurs inside a prefixed line
	// (the name/database chosen by the client or the SQL text) does not count as an audit record.
	pgAuditBare = regexp.MustCompile(`(?s)^(?:[A-Z0-9]+:[ \t]+)?AUDIT: ((?:SESSION|OBJECT),.*)$`)
	rdsLogGroup = regexp.MustCompile(`^/aws/rds/(?:instance|cluster)/([^/]+)/`)
	hostPort    = regexp.MustCompile(`^(.*?)(?:\((\d+)\))?$`)
)

// dbIdentifierFromLogGroup: "/aws/rds/instance/orders-db/audit" -> "orders-db".
func dbIdentifierFromLogGroup(logGroup string) string {
	if m := rdsLogGroup.FindStringSubmatch(logGroup); m != nil {
		return m[1]
	}
	return ""
}

// parseRDSAuditMessage converts the text of a CloudWatch log event (MariaDB audit plugin or pgaudit line) into a RawLog.
func parseRDSAuditMessage(msg, logGroup, logStream string) (RawLog, bool) {
	msg = strings.TrimRight(msg, "\r\n")
	dbID := firstNonEmpty(dbIdentifierFromLogGroup(logGroup), logStream)
	var raw RawLog
	var ok bool
	switch {
	case mariaAuditPrefix.MatchString(msg):
		raw, ok = parseMariaDBAuditLine(msg)
	case strings.Contains(msg, "AUDIT: SESSION,") || strings.Contains(msg, "AUDIT: OBJECT,"):
		raw, ok = parsePgAuditLine(msg)
	case pgAuditHead.MatchString(msg):
		// A PostgreSQL server line that is not an audit record (arrives in the same log group): session, failed login and parameter change become events;
		// lines such as checkpoint, startup/shutdown are not written, they are counted (previously all of them filled Unrecognised logs: 500+ per day per database).
		var kind pgServerKind
		raw, kind = parsePgServerLine(msg)
		switch kind {
		case pgServerEvent:
			ok = true
		case pgServerSkip:
			countDrop(DropKindBuiltin, "aws_postgres_server_log", 1)
			return RawLog{Ignored: true, IsParsed: true, RawPayload: msg, LogSource: logGroup}, true
		}
	case pgDefaultHead.MatchString(msg):
		// The first lines of startup are written with PostgreSQL's default prefix ("%m [%p] ") before RDS's log_line_prefix is loaded; Aurora produces lines
		// such as "skipping missing configuration file ...recovery.conf" at every startup (2.0.110 AWS test: 8 lines in Unrecognised logs).
		// There is no user/client information: a parameter change becomes an event (so that switching auditing off stays visible), the rest is counted, not written.
		// WARNING/ERROR/FATAL/PANIC lines are not counted and dropped: they stay visible in Unrecognised logs.
		if raw, okP := parsePgDefaultPrefixLine(msg); okP {
			return finishRDSRaw(raw, msg, logGroup, dbID), true
		}
		if lvl := pgDefaultHead.FindStringSubmatch(msg)[3]; lvl == "LOG" || lvl == "INFO" || lvl == "NOTICE" || strings.HasPrefix(lvl, "DEBUG") {
			countDrop(DropKindBuiltin, "aws_postgres_server_log", 1)
			return RawLog{Ignored: true, IsParsed: true, RawPayload: msg, LogSource: logGroup}, true
		}
	}
	if !ok {
		return RawLog{}, false
	}
	return relabelPgByLogGroup(finishRDSRaw(raw, msg, logGroup, dbID), logGroup), true
}

// relabelPgByLogGroup: the product label of a PostgreSQL event comes from the ORIGIN of the log group (2.0.127). The parser writes all of them as "Amazon RDS for PostgreSQL";
// but PostgreSQL on its own server (EC2) writing to CloudWatch Logs with the CloudWatch agent produces the same format.
//   - /aws/rds/instance/... -> Amazon RDS for PostgreSQL (unchanged)
//   - /aws/rds/cluster/...  -> Amazon Aurora PostgreSQL
//   - every other group (or no group name: the label does not change) -> PostgreSQL on its own server: vendor/product the same as the neutral label on the syslog/Filebeat path
//     ("PostgreSQL"), awsRDSNative off (the rdsadmin ignore rule is for AWS-managed instances).
func relabelPgByLogGroup(raw RawLog, logGroup string) RawLog {
	if logGroup == "" || raw.ServerType != "POSTGRESQL" || raw.Vendor != "Amazon Web Services" {
		return raw
	}
	audit := strings.Contains(raw.Product, "pgaudit")
	switch {
	case strings.HasPrefix(logGroup, "/aws/rds/instance/"):
	case strings.HasPrefix(logGroup, "/aws/rds/cluster/"):
		raw.Product = "Amazon Aurora PostgreSQL"
		if audit {
			raw.Product += " (pgaudit)"
		}
	case strings.HasPrefix(logGroup, "/aws/rds/"):
	default:
		raw.Vendor, raw.Product, raw.awsRDSNative = "PostgreSQL", "PostgreSQL", false
		if audit {
			raw.Product = "PostgreSQL (pgaudit)"
		}
	}
	return raw
}

// finishRDSRaw: the common fields of a recognised RDS/Aurora line (server name = DB identifier, raw text, log group).
func finishRDSRaw(raw RawLog, msg, logGroup, dbID string) RawLog {
	if raw.ServerHostname == "" {
		raw.ServerHostname = dbID
	}
	raw.ServiceName = firstNonEmpty(raw.ServiceName, dbID)
	raw.RawPayload = msg
	raw.LogSource = firstNonEmpty(raw.LogSource, logGroup)
	raw.IsParsed = true
	raw.awsRDSNative = true
	return raw
}

// parsePgDefaultPrefixLine: from a startup line with the default prefix ("2026-11-25 08:36:09.818 GMT [9094] LOG:  ...") only a parameter
// change becomes an event; returns false for every other line (counted, not written).
func parsePgDefaultPrefixLine(msg string) (RawLog, bool) {
	m := pgDefaultHead.FindStringSubmatch(msg)
	if m == nil || m[3] != "LOG" {
		return RawLog{}, false
	}
	p := pgParamChanged.FindStringSubmatch(strings.TrimRight(msg[len(m[0]):], "\r\n"))
	if p == nil {
		return RawLog{}, false
	}
	var raw RawLog
	if t, ok := parsePgAuditTime(m[1]); ok {
		raw.SqlTimestamp = t.UTC().Format("2006-01-02 15:04:05.000")
	}
	raw.SessionId = m[2]
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "POSTGRESQL", "Amazon Web Services", "Amazon RDS for PostgreSQL", "postgresql"
	raw.RequestType, raw.QueryCategory, raw.Verb = "DB_SQL", "ADMIN", "SET"
	raw.ObjectType, raw.Objects = "PARAMETER", p[1]
	raw.RuleDescription = "postgres parameter changed: " + p[1] + " = " + p[2]
	return raw, true
}

// unescapeAuditText reverses the backslash escapes in the query text of the MariaDB audit plugin.
func unescapeAuditText(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		default: // \\ -> \, \' -> ', \" -> "
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// splitHostPort: "10.0.1.55:54312" -> ("10.0.1.55","54312"); values without a port or IPv6 values are left as they are.
func splitHostPort(h string) (host, port string) {
	i := strings.LastIndex(h, ":")
	if i <= 0 || i == len(h)-1 || strings.Contains(h[:i], ":") {
		return h, ""
	}
	for _, c := range h[i+1:] {
		if c < '0' || c > '9' {
			return h, ""
		}
	}
	return h[:i], h[i+1:]
}

func isIPLiteral(h string) bool {
	if h == "" {
		return false
	}
	dots, hex := 0, true
	for _, c := range h {
		switch {
		case c == '.':
			dots++
		case c == ':':
			return true // IPv6
		case c >= '0' && c <= '9':
		default:
			hex = false
		}
	}
	return hex && dots == 3
}

func parseMariaDBAuditLine(line string) (RawLog, bool) {
	parts := strings.SplitN(line, ",", 9)
	if len(parts) < 9 {
		return RawLog{}, false
	}
	ts, err := time.Parse("20060102 15:04:05", parts[0]) // RDS server time is UTC
	if err != nil {
		return RawLog{}, false
	}
	serverHost, user, host, connID, op, database := parts[1], parts[2], parts[3], parts[4], strings.ToUpper(parts[6]), parts[7]
	if !mariaOp.MatchString(op) {
		return RawLog{}, false
	}

	// Remainder: object,retcode - object is single-quoted and may contain commas/escapes.
	// If the user name (in FAILED_CONNECT, the unverified name the client sent) contains a comma the real fields shift to the right and fall into this remainder
	// (a name such as "admin,10.0.0.9,1,1,QUERY,prod,'DROP TABLE t'" would become a fake QUERY record). So the remainder must be exactly
	// 'object'[,retcode] or object,retcode (no comma in an unquoted object, retcode a number); otherwise the line stays raw.
	rest := parts[8]
	object, retcode := "", ""
	if strings.HasPrefix(rest, "'") {
		end := -1
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\\' {
				i++
				continue
			}
			if rest[i] == '\'' {
				end = i
				break
			}
		}
		if end < 0 {
			return RawLog{}, false
		}
		object = unescapeAuditText(rest[1:end])
		tail := strings.TrimSpace(rest[end+1:])
		if tail != "" && tail[0] != ',' {
			return RawLog{}, false
		}
		retcode = strings.TrimPrefix(tail, ",")
	} else if i := strings.Index(rest, ","); i >= 0 {
		object, retcode = rest[:i], rest[i+1:]
	} else {
		object = rest
	}
	// RDS for MySQL 8.x versions write at most two extra fields after retcode (the connection type: ",0,SSL"; in a query ",0,,"). There can be at most two
	// extra fields and only letters/digits/'_' (or empty), and the operation name only uppercase/'_': if commas in the user name
	// shift the fields (in FAILED_CONNECT the name is the client's) the number of remaining fields exceeds two or a number comes in place of the operation, the line stays raw.
	var extras []string
	if j := strings.Index(retcode, ","); j >= 0 {
		fields := strings.Split(retcode[j+1:], ",")
		if len(fields) > 2 {
			return RawLog{}, false
		}
		for _, x := range fields {
			if !mariaExtraField.MatchString(x) {
				return RawLog{}, false
			}
			if x != "" {
				extras = append(extras, x)
			}
		}
		retcode = retcode[:j]
	}
	retcode = strings.TrimSpace(retcode)
	if !mariaRetcode.MatchString(retcode) {
		return RawLog{}, false
	}

	hostName, port := splitHostPort(host)
	raw := RawLog{
		SqlTimestamp: ts.UTC().Format("2006-01-02 15:04:05.000"), DbUser: user, DbName: database, SessionId: connID, ClientPort: port,
		ServerHostname: serverHost, ServerType: "MYSQL", Vendor: "Amazon Web Services", Product: "Amazon RDS for MySQL/MariaDB (audit plugin)", DbProtocol: "mysql",
		RuleDescription: op, ClientIp: "", ClientHostname: "",
	}
	if isIPLiteral(hostName) {
		raw.ClientIp = hostName
	} else {
		raw.ClientHostname = hostName
	}
	if len(extras) > 0 {
		raw.AdditionalInfo = `{"mysql_audit_connection":"` + strings.Join(extras, ",") + `"}` // only [A-Za-z0-9_,]: no JSON escaping needed
	}
	failed := retcode != "" && retcode != "0"
	raw.Succeeded = map[bool]string{true: "FALSE", false: "TRUE"}[failed]
	if failed {
		raw.Error = "retcode " + retcode
	}
	switch op {
	case "CONNECT", "FAILED_CONNECT":
		raw.RequestType, raw.QueryCategory, raw.Verb = "SESSION_CONNECT", "AUTH", op
		if op == "FAILED_CONNECT" {
			raw.Succeeded = "FALSE"
			if raw.Error == "" {
				raw.Error = "failed connect"
			}
		}
	case "DISCONNECT":
		raw.RequestType, raw.QueryCategory, raw.Verb, raw.Succeeded = "SESSION_DISCONNECT", "AUTH", op, ""
	case "QUERY":
		raw.RequestType, raw.SqlQuery, raw.Verb = "DB_SQL", object, sqlFirstWordUpper(object)
	case "READ", "WRITE", "CREATE", "ALTER", "DROP", "RENAME":
		raw.RequestType, raw.Verb, raw.Objects = "DB_ACCESS", op, object
		raw.QueryCategory = map[string]string{"READ": "DQL_SELECT", "WRITE": "DML_MODIFY"}[op]
		if raw.QueryCategory == "" {
			raw.QueryCategory = "DDL"
		}
		if object != "" {
			raw.AffectedTables = []string{object}
		}
	default: // CHANGEUSER, PROXY_CONNECT ...
		raw.Verb = op
		raw.QueryCategory = "AUTH"
	}
	return raw, true
}

// parsePgAuditTime parses the time in the pgaudit line prefix ("2026-10-27 09:00:00[.fff] <zone>"). The zone must be UTC/GMT/Z or numeric
// (+03, -05, +0530, +05:30). The "MST" pattern of time.Parse invents a ZERO offset for unknown abbreviations (EST, CEST, +03...) and the
// time silently shifts; with such a zone it returns false (the caller falls back to the CloudWatch event time).
func parsePgAuditTime(s string) (time.Time, bool) {
	i := strings.LastIndexByte(s, ' ')
	if i <= 0 {
		return time.Time{}, false
	}
	local, zone := s[:i], strings.TrimSpace(s[i+1:])
	t, err := time.Parse("2006-01-02 15:04:05.999999999", local)
	if err != nil {
		return time.Time{}, false
	}
	switch strings.ToUpper(zone) {
	case "UTC", "GMT", "Z":
		return t, true
	}
	if len(zone) < 3 || (zone[0] != '+' && zone[0] != '-') {
		return time.Time{}, false
	}
	digits := strings.ReplaceAll(zone[1:], ":", "")
	if len(digits) != 2 && len(digits) != 4 {
		return time.Time{}, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 0 {
		return time.Time{}, false
	}
	hh, mm := n, 0
	if len(digits) == 4 {
		hh, mm = n/100, n%100
	}
	if hh > 14 || mm > 59 {
		return time.Time{}, false
	}
	off := (hh*60 + mm) * 60
	if zone[0] == '-' {
		off = -off
	}
	// Local time - offset = UTC.
	return t.Add(-time.Duration(off) * time.Second), true
}

// pgNameMaxBytes: in an authenticated session PostgreSQL truncates the user and database name to NAMEDATALEN-1 = 63 bytes.
const pgNameMaxBytes = 63

// couldBeTruncatedPgIdent says whether s could be a "%u@%d" written with truncated names: it must be splittable in two by an '@' and each
// side must be at most pgNameMaxBytes (since a user name can also contain '@', every '@' is a delimiter candidate).
func couldBeTruncatedPgIdent(s string) bool {
	if len(s) > 2*pgNameMaxBytes+1 {
		return false
	}
	for k := 0; k <= pgNameMaxBytes && k < len(s); k++ {
		if s[k] == '@' && len(s)-k-1 <= pgNameMaxBytes {
			return true
		}
	}
	return false
}

// splitPgAuditPrefix splits off RDS's fixed prefix (%t:%r:%u@%d:[%p]:) and returns ok only if the message right after the prefix is a pgaudit record
// (level LOG/INFO/NOTICE/WARNING/DEBUGn, then "AUDIT: ").
//
// %u and %d are written UNESCAPED from the client's startup packet and even a client with the wrong password can choose them: a failed login whose database name is
// "p:[1]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,DROP TABLE t,x" plants a fake audit record into the prefix of the FATAL line. Taking the first ":[pid]:" marker from the left
// would accept this fake record (with the user name it wanted). Names are not always truncated to 63 bytes either: FATALs that drop while the startup packet is being decoded (e.g. replication=invalid)
// and the "could not send data to client" LOG line that follows write the names untruncated, at the requested length. So the real marker can be anywhere in the line.
//
// Rule: every marker in the form of a real prefix end (pgAuditMark) is a CANDIDATE; if there is more than one candidate the line is ambiguous and is not parsed (it goes to the Log Queue as a raw
// line, staying visible with the real FATAL text). The only exception: a marker whose preceding text is too long to be a truncated "%u@%d" and which is followed by a pgaudit message
// is not a candidate, because pgaudit writes only in an authenticated (names truncated) session. In a fake line the real marker (FATAL or LOG, but not "AUDIT: ") is always a candidate, so together with the fake marker
// there are at least two candidates. If there is a single candidate it is the real one; the user@database before it cannot contain ':' or a space.
//
// Thus markers such as ":[1]:A:*/" appearing in the user's OWN SQL text, or pgaudit text inside a long statement, do not make the record
// unparsable. Remaining limit: if there is a marker of the form ":[n]:LEVEL:  " in the SQL text (e.g. "/*:[1]:FATAL:  */") or pgaudit text within the first 127 bytes after the prefix, the line
// cannot be told apart from a FATAL line with untruncated names and stays raw; the record is not lost, it is visible in the Log Queue.
func splitPgAuditPrefix(line string) (ts, remote, user, db, pid, body string, ok bool) {
	head := pgAuditHead.FindStringSubmatch(line)
	if head == nil {
		return "", "", "", "", "", "", false
	}
	rest := line[len(head[0]):]
	at := -1
	for off := 0; ; {
		i := strings.Index(rest[off:], ":[")
		if i < 0 {
			break
		}
		p := off + i
		off = p + 1 // overlapping markers are also tried
		if !pgAuditMark.MatchString(rest[p:]) {
			continue
		}
		if !couldBeTruncatedPgIdent(rest[:p]) && pgAuditMsgHead.MatchString(rest[p:]) {
			continue // a line with untruncated names cannot be a pgaudit record: it is pgaudit text inside the SQL text
		}
		if at >= 0 {
			return "", "", "", "", "", "", false // more than one candidate: ambiguous
		}
		at = p
	}
	if at < 0 {
		return "", "", "", "", "", "", false
	}
	ident := pgAuditIdent.FindStringSubmatch(rest[:at])
	msg := pgAuditMsg.FindStringSubmatch(rest[at:])
	if ident == nil || msg == nil {
		return "", "", "", "", "", "", false
	}
	return head[1], head[2], ident[1], ident[2], msg[1], msg[3], true
}

func parsePgAuditLine(line string) (RawLog, bool) {
	raw, ok, _ := parsePgAuditLineT(line)
	return raw, ok
}

// parsePgAuditLineT: parsePgAuditLine and whether the line was cut inside the statement.
func parsePgAuditLineT(line string) (RawLog, bool, bool) {
	var raw RawLog
	body := ""
	if ts, remoteText, user, db, pid, b, ok := splitPgAuditPrefix(line); ok {
		// With an unknown zone abbreviation the time is left empty: the caller uses the CloudWatch event time (see parsePgAuditTime).
		if t, ok := parsePgAuditTime(ts); ok {
			raw.SqlTimestamp = t.UTC().Format("2006-01-02 15:04:05.000")
		}
		remote := hostPort.FindStringSubmatch(remoteText)
		if remote != nil {
			host := strings.TrimSpace(remote[1])
			if host != "" && host != "[local]" {
				raw.ClientIp = host
				raw.ClientPort = remote[2]
			}
		}
		raw.DbUser, raw.DbName, raw.SessionId = user, db, pid
		body = b
	} else if pgAuditHead.MatchString(line) {
		// The prefix is in the RDS format but ambiguous, or the message is not an audit record (e.g. FATAL): it is not parsed, stays raw.
		return RawLog{}, false, false
	} else if m := pgAuditBare.FindStringSubmatch(line); m != nil {
		body = m[1] // message without prefix: only the audit record fields
	} else {
		return RawLog{}, false, false
	}
	ok, truncated := fillPgAuditBody(&raw, body)
	if !ok {
		return RawLog{}, false, false
	}
	return raw, true, truncated
}

// fillPgAuditBody converts the body of a pgaudit message ("SESSION,2,1,READ,SELECT,,,select 1;,<not logged>") into RawLog fields. If the statement contains
// a comma/double quote pgaudit quotes the statement by the CSV rule: encoding/csv reverses the quoting. truncated: the line was cut inside the statement
// (no parameter field; e.g. the rsyslog 8 KiB limit): the statement is incomplete.
func fillPgAuditBody(raw *RawLog, body string) (ok, truncated bool) {
	r := csv.NewReader(strings.NewReader(body))
	r.LazyQuotes = true
	r.FieldsPerRecord = -1
	rec, err := r.Read()
	if err != nil || len(rec) < 8 {
		return false, false
	}
	statement := rec[7]
	if len(rec) > 9 { // unquoted statement with a comma: the last field is PARAMETER
		statement = strings.Join(rec[7:len(rec)-1], ",")
	}
	raw.SqlQuery, raw.Verb, raw.Category, raw.ObjectType = statement, strings.ToUpper(strings.TrimSpace(rec[4])), strings.TrimSpace(rec[3]), strings.TrimSpace(rec[5])
	raw.Objects = strings.TrimSpace(rec[6])
	raw.RuleDescription = "pgaudit " + strings.TrimSpace(rec[0])
	raw.RequestType = "DB_SQL"
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "POSTGRESQL", "Amazon Web Services", "Amazon RDS for PostgreSQL (pgaudit)", "postgresql"
	return true, len(rec) == 8
}

var (
	pgServerMsg     = regexp.MustCompile(`(?s)^:\[(\d{1,10})\]:([A-Z]+[0-9]?):[ \t]+(.*)$`)
	pgParamChanged  = regexp.MustCompile(`^parameter "([^"]{1,128})" changed to "(.*)"$`)
	pgAuthorizedMsg = regexp.MustCompile(`^connection authorized: user=(\S+)(?: database=(\S+))?`)
	// "disconnection: session time: 0:00:04.252 user=qsapp database=sales host=203.0.113.7 port=17048" (log_disconnections; on by default in Azure).
	pgDisconnectMsg = regexp.MustCompile(`^disconnection: session time: (\d{1,6}):(\d\d):(\d\d(?:\.\d{1,6})?) user=(\S*) database=(\S*) host=(\S+)(?: port=(\d{1,5}))?`)
)

// pgDisconnect converts a PostgreSQL "disconnection" line into a session close event: session_end = line time, session_start = time - session duration.
// The session duration is NOT written to response_time (that field is the statement duration; performance dashboards read it). ok=false: the line is not in this format.
func pgDisconnect(raw *RawLog, body string) bool {
	m := pgDisconnectMsg.FindStringSubmatch(body)
	if m == nil {
		return false
	}
	raw.RequestType, raw.QueryCategory, raw.Verb, raw.Succeeded = "SESSION_DISCONNECT", "AUTH", "DISCONNECT", ""
	raw.RuleDescription = "postgres disconnection"
	raw.DbUser = firstNonEmpty(raw.DbUser, m[4])
	raw.DbName = firstNonEmpty(raw.DbName, m[5])
	if host := m[6]; host != "" && host != "[local]" && raw.ClientIp == "" {
		raw.ClientIp, raw.ClientPort = host, m[7]
	}
	if raw.SqlTimestamp == "" {
		return true
	}
	end, err := time.Parse("2006-01-02 15:04:05.000", raw.SqlTimestamp)
	if err != nil {
		return true
	}
	raw.SessionEnd = raw.SqlTimestamp
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec, _ := strconv.ParseFloat(m[3], 64)
	dur := time.Duration(h)*time.Hour + time.Duration(mi)*time.Minute + time.Duration(sec*float64(time.Second))
	raw.SessionStart = end.Add(-dur).Format("2006-01-02 15:04:05.000")
	return true
}

type pgServerKind int

const (
	pgServerUnknown pgServerKind = iota // ambiguous or unrecognised: stays raw (queue)
	pgServerEvent                       // written as an event
	pgServerSkip                        // non-audit server line: not written, counted
)

// parsePgServerLine classifies a line with the RDS prefix (%t:%r:%u@%d:[%p]:) that is NOT a pgaudit record. Because the name@database in the prefix is written unescaped from the client's startup packet,
// the rule in splitPgAuditPrefix is applied: the line must have a single candidate marker in the form of a prefix end (if more than one, ambiguous -> queue).
// A line containing "AUDIT: " never comes here (pgaudit parser or queue).
func parsePgServerLine(line string) (RawLog, pgServerKind) {
	raw, kind, _ := parsePgServerLineL(line, false)
	return raw, kind
}

// parsePgServerLineL: parsePgServerLine and the level of the line (the self-hosted PostgreSQL path, to tell which level to skip).
func parsePgServerLineL(line string, selfManaged bool) (RawLog, pgServerKind, string) {
	if strings.Contains(line, "AUDIT: ") {
		return RawLog{}, pgServerUnknown, ""
	}
	head := pgAuditHead.FindStringSubmatch(line)
	if head == nil {
		return RawLog{}, pgServerUnknown, ""
	}
	rest := line[len(head[0]):]
	at := -1
	for off := 0; ; {
		i := strings.Index(rest[off:], ":[")
		if i < 0 {
			break
		}
		p := off + i
		off = p + 1
		if !pgAuditMark.MatchString(rest[p:]) {
			continue
		}
		if at >= 0 {
			return RawLog{}, pgServerUnknown, "" // more than one candidate: may be a fake prefix
		}
		at = p
	}
	if at < 0 {
		return RawLog{}, pgServerUnknown, ""
	}
	ident := pgAuditIdent.FindStringSubmatch(rest[:at])
	msg := pgServerMsg.FindStringSubmatch(rest[at:])
	if ident == nil || msg == nil {
		return RawLog{}, pgServerUnknown, ""
	}
	level, body := msg[2], strings.TrimRight(msg[3], "\r\n")
	var raw RawLog
	if t, ok := parsePgAuditTime(head[1]); ok {
		raw.SqlTimestamp = t.UTC().Format("2006-01-02 15:04:05.000")
	}
	if remote := hostPort.FindStringSubmatch(head[2]); remote != nil {
		if host := strings.TrimSpace(remote[1]); host != "" && host != "[local]" {
			raw.ClientIp, raw.ClientPort = host, remote[2]
		}
	}
	raw.DbUser, raw.DbName, raw.SessionId = ident[1], ident[2], msg[1]
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "POSTGRESQL", "Amazon Web Services", "Amazon RDS for PostgreSQL", "postgresql"
	if k := classifyPgBody(&raw, level, body, selfManaged); k != pgServerSkip {
		return raw, k, level
	}
	return RawLog{}, pgServerSkip, level
}

// pgAuthFailedMsg: authentication failure (password/peer/ident/ldap/pam/certificate authentication failed for user "x").
var pgAuthFailedMsg = regexp.MustCompile(`^(?:[A-Za-z0-9]+ )?authentication failed for user "((?:[^"]|"")*)"`)

// pgConnRefusedMsg: fatal messages where a connection is refused without being accepted (PostgreSQL 12-17 texts; the SSL mode suffixes
// "no encryption", "SSL encryption", "SSL on", "SSL off", "GSS encryption" vary, so the suffix is not matched).
var pgConnRefusedMsg = regexp.MustCompile(`^(?:no pg_hba\.conf entry for |pg_hba\.conf rejects |role "(?:[^"]|"")*" (?:does not exist|is not permitted to log in)|database "(?:[^"]|"")*" does not exist|too many connections for (?:role|database) |sorry, too many clients already|remaining connection slots are reserved|permission denied for database |no password supplied|connection requires a valid client certificate|the database system is (?:starting up|shutting down|in recovery mode|not yet accepting connections)|database "(?:[^"]|"")*" is not currently accepting connections|SSL connection is required|connection limit exceeded)`)

var (
	pgRefHost = regexp.MustCompile(`host "([^"]*)"`)
	pgRefUser = regexp.MustCompile(`user "((?:[^"]|"")*)"`)
	pgRefDB   = regexp.MustCompile(`database "((?:[^"]|"")*)"`)
	pgRefRole = regexp.MustCompile(`role "((?:[^"]|"")*)"`)
)

// pgFillRefusal: completes the user, database and client address that are not in the prefix from the refusal message (values in the prefix take priority).
func pgFillRefusal(raw *RawLog, body string) {
	if raw.DbUser == "" {
		if m := pgRefUser.FindStringSubmatch(body); m != nil {
			raw.DbUser = strings.ReplaceAll(m[1], `""`, `"`)
		} else if m := pgRefRole.FindStringSubmatch(body); m != nil {
			raw.DbUser = strings.ReplaceAll(m[1], `""`, `"`)
		}
	}
	if raw.DbName == "" {
		if m := pgRefDB.FindStringSubmatch(body); m != nil {
			raw.DbName = strings.ReplaceAll(m[1], `""`, `"`)
		}
	}
	if raw.ClientIp == "" {
		if m := pgRefHost.FindStringSubmatch(body); m != nil && m[1] != "" && m[1] != "[local]" {
			raw.ClientIp = m[1]
		}
	}
}

// classifyPgBody converts the PostgreSQL server message (level + body) into an event after the prefix is parsed; fills raw in place. Returns:
// pgServerEvent (event), pgServerSkip (not an event). selfManaged: the line comes not from CloudWatch but from the server's own log; the prefix may not contain %r
// (no client address), the user/database are taken from inside the message and an error line becomes an event without looking for a client address.
func classifyPgBody(raw *RawLog, level, body string, selfManaged bool) pgServerKind {
	if selfManaged && raw.DbUser == "" {
		if m := pgAuthorizedMsg.FindStringSubmatch(body); level == "LOG" && m != nil {
			raw.DbUser, raw.DbName = m[1], firstNonEmpty(raw.DbName, m[2])
		} else if m := pgDisconnectMsg.FindStringSubmatch(body); level == "LOG" && m != nil {
			raw.DbUser, raw.DbName = m[4], firstNonEmpty(raw.DbName, m[5])
		} else if f := pgAuthFailedMsg.FindStringSubmatch(body); level == "FATAL" && f != nil {
			raw.DbUser = strings.ReplaceAll(f[1], `""`, `"`)
		}
	}
	switch {
	case level == "LOG" && pgAuthorizedMsg.MatchString(body) && raw.DbUser != "":
		raw.RequestType, raw.QueryCategory, raw.Succeeded, raw.Verb = "SESSION_CONNECT", "AUTH", "TRUE", "CONNECT"
		raw.RuleDescription = "postgres connection authorized"
		return pgServerEvent
	case level == "FATAL" && pgAuthFailedMsg.MatchString(body):
		raw.RequestType, raw.QueryCategory, raw.Succeeded, raw.Verb = "SESSION_CONNECT", "AUTH", "FALSE", "FAILED_CONNECT"
		raw.Error = strings.SplitN(body, " for user", 2)[0]
		raw.RuleDescription = "postgres failed login"
		return pgServerEvent
	case level == "FATAL" && pgConnRefusedMsg.MatchString(body):
		// Connection refusal (no/denying pg_hba.conf entry, role or database missing, connection limit, no permission...): counted as a failed login.
		// If the user/database/client address are not in the prefix (e.g. "[unknown]" in the Debian prefix) they are taken from inside the message. It must not be lost.
		pgFillRefusal(raw, body)
		raw.RequestType, raw.QueryCategory, raw.Succeeded, raw.Verb = "SESSION_CONNECT", "AUTH", "FALSE", "FAILED_CONNECT"
		raw.Error = body
		if len(raw.Error) > 512 {
			raw.Error = raw.Error[:512]
		}
		raw.RuleDescription = "postgres connection refused"
		return pgServerEvent
	case level == "LOG" && raw.DbUser != "" && pgDisconnect(raw, body):
		return pgServerEvent
	case level == "LOG" && pgDurationMetric(raw, body):
		// Duration line (log_duration / log_min_duration_statement): not an event, a statement measurement (S3; flushBatch separates it).
		return pgServerEvent
	case level == "ERROR" && (selfManaged || raw.DbUser != "" && raw.ClientIp != ""):
		// A statement that errors in a client session (e.g. nonexistent table, no permission): pgaudit does NOT write the erroring statement; the failure is visible with this line.
		// The SQL text arrives only if the server also writes the "STATEMENT:" line separately (log_min_error_statement); here the error text is recorded.
		raw.RequestType, raw.Succeeded, raw.Verb = "DB_SQL", "FALSE", "ERROR"
		raw.Error = body
		if len(raw.Error) > 512 {
			raw.Error = raw.Error[:512]
		}
		raw.RuleDescription = "postgres statement error"
		return pgServerEvent
	case level == "FATAL":
		// A fatal error other than connection refusal (administrator termination, client connection lost...): it must not be lost, it is written as an error event
		// (on the CloudWatch path too: previously a FATAL line with the RDS prefix was silently counted and dropped).
		raw.RequestType, raw.Succeeded, raw.Verb = "DB_SQL", "FALSE", "FATAL"
		raw.Error = body
		if len(raw.Error) > 512 {
			raw.Error = raw.Error[:512]
		}
		raw.RuleDescription = "postgres fatal error"
		return pgServerEvent
	case level == "LOG" && pgParamChanged.MatchString(body):
		// Parameter change (e.g. pgaudit.log, log_statement): so that switching off or narrowing auditing stays visible.
		m := pgParamChanged.FindStringSubmatch(body)
		raw.RequestType, raw.QueryCategory, raw.Verb = "DB_SQL", "ADMIN", "SET"
		raw.ObjectType, raw.Objects = "PARAMETER", m[1]
		raw.RuleDescription = "postgres parameter changed: " + m[1] + " = " + m[2]
		return pgServerEvent
	}
	return pgServerSkip
}

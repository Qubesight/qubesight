// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// PostgreSQL running on its own server (self-managed): log lines arrive via syslog (5140/6514, rsyslog imfile) or Filebeat->Kafka (filebeat-db-logs).
// The parser on the CloudWatch path (rdsaudit.go) works AS IS; this file adds only the transport layer (syslog header, Filebeat server name) and
// two differences specific to its own server:
//   - Supported prefixes: the guide's recommended "%t:%r:%u@%d:[%p]:", PostgreSQL's default "%m [%p] " and the default of the Debian/Ubuntu package
//     "%m [%p] %q%u@%d ". Any other prefix is NOT RECOGNISED (the line goes to Unrecognised logs as before): recognition depends on the prefix format at the start of the line,
//     MongoDB/Couchbase JSON, LEEF and other syslog/Filebeat sources never enter here.
//   - The event time is only the PostgreSQL time inside the line (the syslog header's time is NEVER used); if the time cannot be resolved (e.g. "CEST") the line is
//     not recognised and stays visible in the queue. Server identity = the sending machine name (the HOSTNAME of the syslog header; if absent the remote end of the connection;
//     in Filebeat host.name).
// The rule the user taught runs in Vector and recognises the line first; only lines that no rule recognised arrive here (the rule wins).

// pgDebianHead: if the user/database are not yet known the Debian/Ubuntu package writes "[unknown]@[unknown]" (the "connection received" line of every connection).
var pgDebianHead = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? [A-Za-z0-9+\-]+) \[(\d{1,10})\] (\[unknown\]|[^\s@:\[\]]+)@(\[unknown\]|[^\s:\[\]]+) ([A-Z]+[0-9]?):[ \t]+`)

// pgLetterZone: the lettered time zone abbreviation of the timestamp at the start of the line (CET, EST, IST...); UTC/GMT/Z are already resolved.
var pgLetterZone = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)?) ([A-Za-z]{2,5})([ :\[])`)

// pgZoneAbbrev: common unambiguous lettered time zone abbreviations (UTC offset in seconds). Ambiguous ones such as IST (India/Israel/Ireland) and BST are
// DELIBERATELY absent. North American names such as CST/EST are taken with their meaning in PostgreSQL's own table.
var pgZoneAbbrev = map[string]int{
	"CET": 3600, "CEST": 7200, "EET": 7200, "EEST": 10800, "TRT": 10800, "MSK": 10800,
	"EST": -5 * 3600, "EDT": -4 * 3600, "CST": -6 * 3600, "CDT": -5 * 3600, "MST": -7 * 3600, "MDT": -6 * 3600, "PST": -8 * 3600, "PDT": -7 * 3600,
}

// pgApplyTransportZone: lettered abbreviation. UTC/GMT/Z are already resolved; an abbreviation in pgZoneAbbrev is converted to a numeric offset (lab E9: a CET log_timezone
// was written with the wrong time on a shipping machine in a different time zone). For an abbreviation not in the table the offset is taken from the TRANSPORT layer (RFC 5424 header offset,
// Filebeat event.timezone; common helper hanaLoc) and the event is marked with qs_time_zone_assumed; if there is no offset either the line stays as it is and is not recognised
// (the event time is not invented).
func pgApplyTransportZone(line string, loc *time.Location) (string, bool) {
	m := pgLetterZone.FindStringSubmatch(line)
	if m == nil {
		return line, false
	}
	name := strings.ToUpper(m[2])
	switch name {
	case "UTC", "GMT", "Z":
		return line, false
	}
	off, known := pgZoneAbbrev[name]
	if !known {
		if loc == nil {
			return line, false
		}
		_, off = time.Now().In(loc).Zone()
		if t, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", m[1], loc); err == nil {
			_, off = t.Zone()
		}
	}
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	return fmt.Sprintf("%s %c%02d%02d%s%s", m[1], sign, off/3600, off%3600/60, m[3], line[len(m[0]):]), !known
}

// syslogHeaderLoc: the time offset in an RFC 5424 (and RFC 3339-time rsyslog) header; nil if the offset is zero or there is no header (a lettered abbreviation is not resolved).
func syslogHeaderLoc(line string) *time.Location {
	m := syslogHeaderTime.FindStringSubmatch(line)
	if m == nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, m[1])
	if err != nil {
		return nil
	}
	if _, off := t.Zone(); off != 0 {
		return t.Location()
	}
	return nil
}

var syslogHeaderTime = regexp.MustCompile(`^<\d{1,3}>(?:[1-9]\d? )?(\d{4}-\d\d-\d\dT\S+) `)

// pgAuditBareBody: the pgaudit message that comes after the level in a line with the default prefix ("AUDIT: SESSION,...").
var pgAuditBareBody = regexp.MustCompile(`(?s)^AUDIT: ((?:SESSION|OBJECT),.*)$`)

// pgNoiseLevels: server levels that can be counted instead of written (not events). If WARNING/ERROR/FATAL/PANIC are not recognised they stay visible in the queue.
func pgNoiseLevel(level string) bool {
	switch level {
	case "LOG", "INFO", "NOTICE", "WARNING", "DETAIL", "HINT", "STATEMENT", "CONTEXT", "QUERY", "LOCATION":
		return true
	}
	return strings.HasPrefix(level, "DEBUG")
}

// parseSelfManagedPostgresLine classifies a single PostgreSQL log entry with the transport header stripped (a multi-line statement joined with "\n").
// pgServerEvent: an event (raw filled); pgServerSkip: a server line that is not an event (counted); pgServerUnknown: this is not a PostgreSQL line or it could not
// be parsed safely (queue).
func parseSelfManagedPostgresLine(line string) (raw RawLog, kind pgServerKind) {
	return parseSelfManagedPostgresLineLoc(line, nil)
}

// parseSelfManagedPostgresLineLoc: loc = the time zone of the transport layer (for a timestamp with a lettered abbreviation; nil: only UTC/GMT/numeric offset).
func parseSelfManagedPostgresLineLoc(line string, loc *time.Location) (raw RawLog, kind pgServerKind) {
	line, zoneAssumed := pgApplyTransportZone(strings.TrimRight(line, "\r\n"), loc)
	truncated := false
	switch {
	case pgAuditHead.MatchString(line):
		if strings.Contains(line, "AUDIT: SESSION,") || strings.Contains(line, "AUDIT: OBJECT,") {
			r, ok, tr := parsePgAuditLineT(line)
			if !ok {
				return RawLog{}, pgServerUnknown
			}
			raw, kind, truncated = r, pgServerEvent, tr
		} else {
			var level string
			raw, kind, level = parsePgServerLineL(line, true)
			if kind == pgServerSkip && !pgNoiseLevel(level) {
				return RawLog{}, pgServerUnknown
			}
		}
	default:
		var ts, pid, user, db, level, body string
		if m := pgDebianHead.FindStringSubmatch(line); m != nil {
			ts, pid, user, db, level, body = m[1], m[2], m[3], m[4], m[5], line[len(m[0]):]
			if user == "[unknown]" {
				user = ""
			}
			if db == "[unknown]" {
				db = ""
			}
		} else if m := pgDefaultHead.FindStringSubmatch(line); m != nil {
			ts, pid, level, body = m[1], m[2], m[3], line[len(m[0]):]
		} else {
			return RawLog{}, pgServerUnknown
		}
		if t, ok := parsePgAuditTime(ts); ok {
			raw.SqlTimestamp = t.UTC().Format("2006-01-02 15:04:05.000")
		}
		raw.DbUser, raw.DbName, raw.SessionId = user, db, pid
		raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "POSTGRESQL", "Amazon Web Services", "Amazon RDS for PostgreSQL", "postgresql"
		if a := pgAuditBareBody.FindStringSubmatch(body); a != nil && pgAuditLevelOK(level) {
			ok, tr := fillPgAuditBody(&raw, a[1])
			if !ok {
				return RawLog{}, pgServerUnknown
			}
			kind, truncated = pgServerEvent, tr
		} else if strings.HasPrefix(body, "AUDIT: ") {
			return RawLog{}, pgServerUnknown
		} else {
			kind = classifyPgBody(&raw, level, strings.TrimRight(body, "\r\n"), true)
			if kind == pgServerSkip && !pgNoiseLevel(level) {
				return RawLog{}, pgServerUnknown
			}
		}
	}
	if kind != pgServerEvent {
		return RawLog{}, kind
	}
	// The event time is the time inside the line; a zone abbreviation that cannot be resolved stays visible in the queue (the event time is not invented).
	if raw.SqlTimestamp == "" {
		return RawLog{}, pgServerUnknown
	}
	// Product name: these lines do not come from Amazon.
	raw.Vendor = "PostgreSQL"
	if strings.Contains(raw.Product, "pgaudit") {
		raw.Product = "PostgreSQL (pgaudit)"
	} else {
		raw.Product = "PostgreSQL"
	}
	raw.IsParsed = true
	switch {
	case truncated && zoneAssumed:
		raw.AdditionalInfo = `{"qs_statement_truncated":"true","qs_time_zone_assumed":"true"}`
	case truncated:
		// The transport cut the line inside the statement (e.g. rsyslog maxMessageSize 8 KiB): the statement is incomplete, the event is still written and marked.
		raw.AdditionalInfo = `{"qs_statement_truncated":"true"}`
	case zoneAssumed:
		raw.AdditionalInfo = `{"qs_time_zone_assumed":"true"}`
	}
	return raw, pgServerEvent
}

func pgAuditLevelOK(level string) bool {
	switch level {
	case "LOG", "INFO", "NOTICE", "WARNING":
		return true
	}
	return strings.HasPrefix(level, "DEBUG")
}

var (
	// RFC 5424: <PRI>VERSION TIMESTAMP HOSTNAME APP-NAME PROCID MSGID STRUCTURED-DATA [MSG]
	syslog5424 = regexp.MustCompile(`(?s)^<\d{1,3}>[1-9]\d? \S+ (\S+) \S+ \S+ \S+ (?:-|(?:\[[^\]]*\])+) ?(.*)$`)
	// RFC 3164: <PRI>Mmm dd hh:mm:ss HOSTNAME [TAG[pid]: ]MSG (also the rsyslog "traditional" format with an RFC 3339 time)
	syslog3164 = regexp.MustCompile(`(?s)^<\d{1,3}>(?:[A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d|\d{4}-\d\d-\d\dT\S+) (\S+) (?:[^\s:\[\]]+(?:\[\d+\])?: ?)?(.*)$`)
	// pgPlainStart: the start of a PostgreSQL entry (a TIME stamp and zone): a raw line without a header is also accepted.
	pgPlainStart = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}`)
)

// splitSyslogHeader: separates the sending machine name and the message from a syslog line. If the header is not recognised and the line starts directly with a PostgreSQL time
// (sent without a header) the message is the line itself.
func splitSyslogHeader(line string) (host, msg string, ok bool) {
	if m := syslog5424.FindStringSubmatch(line); m != nil {
		return nilHost(m[1]), m[2], true
	}
	if m := syslog3164.FindStringSubmatch(line); m != nil {
		return nilHost(m[1]), m[2], true
	}
	if pgPlainStart.MatchString(line) {
		return "", line, true
	}
	return "", "", false
}

func nilHost(h string) string {
	if h == "-" {
		return ""
	}
	return h
}

// rsyslogUnescape: rsyslog escapes control characters on receipt as "#NNN" (octal) (default; with imfile the line end of a multi-line message becomes "#012").
// Only line end, carriage return and tab are reversed.
var rsyslogUnescaper = strings.NewReplacer("#012", "\n", "#015", "\r", "#011", "\t")

// parsePostgresSyslog: is a syslog line that Vector could not recognise with any rule a PostgreSQL log on its own server? peer = the remote end of the
// connection (if the server name is not in the header). The return mode is the same as parseSelfManagedPostgresLine; the event's server name and source arrive filled in.
func parsePostgresSyslog(payload, peer string) (RawLog, pgServerKind) {
	host, msg, ok := splitSyslogHeader(payload)
	if !ok {
		return RawLog{}, pgServerUnknown
	}
	// rsyslog's %msg% field (RFC 5424 template, imfile/imuxsock) starts with a space; a PostgreSQL entry must start with a timestamp (the HANA and Oracle
	// parsers do the same). Only leading spaces are stripped; the prefix format is still checked strictly.
	raw, kind := parseSelfManagedPostgresLineLoc(strings.TrimLeft(rsyslogUnescaper.Replace(msg), " "), syslogHeaderLoc(payload))
	if kind != pgServerEvent {
		if kind == pgServerSkip { // a dropped server line also updates the server's "last audit record" time (auditheartbeat.go)
			return RawLog{ServerHostname: firstNonEmpty(host, peer)}, kind
		}
		return RawLog{}, kind
	}
	raw.ServerHostname = firstNonEmpty(host, peer)
	raw.RawPayload = payload
	raw.LogSource = "syslog"
	if peer != "" {
		raw.LogSource = "syslog:" + peer
	}
	return raw, kind
}

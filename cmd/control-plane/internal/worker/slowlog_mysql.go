// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

// MySQL / MariaDB slow query log (S4). Three paths:
//   - RDS/Aurora: CloudWatch "/aws/rds/instance/<id>/slowquery" group - each event is a query block (format below).
//   - Own server: file + Filebeat (multi-line join; a block starting with "# Time:" or "# User@Host:").
//   - Azure MySQL flexible: diagnostic category "MySqlSlowLogs" (JSON fields: query_time, lock_time, rows_sent, rows_examined, thread_id,
//     sql_text, host, db, user_host, start_time; in Log Analytics format with _d/_s suffixes - azureField reads both).
//
// Block format (MySQL 5.7/8.0, MariaDB):
//
//	# Time: 2026-11-17T10:00:00.123456Z
//	# User@Host: app[app] @ ws1 [10.0.0.9]  Id:    25
//	# Query_time: 2.000213  Lock_time: 0.000010 Rows_sent: 1  Rows_examined: 0
//	use sales;
//	SET timestamp=1794909600;
//	SELECT SLEEP(2);
//
// Marked as a measurement; not written to the event table (stmt_metrics.go).

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	mySlowTime     = regexp.MustCompile(`(?m)^# Time: (\S+)(?: (\S+))?\s*$`)
	mySlowUserHost = regexp.MustCompile(`(?m)^# User@Host: ([^\[\s]*)\[([^\]]*)\] @ ?([^\[\s]*) ?\[([^\]]*)\](?:\s+Id:\s*(\d+))?`)
	mySlowStats    = regexp.MustCompile(`(?m)^# Query_time: ([0-9.]+)\s+Lock_time: ([0-9.]+)\s+Rows_sent: (\d+)\s+Rows_examined: (\d+)(?:\s+Rows_affected: (\d+))?`)
	mySlowSetTS    = regexp.MustCompile(`(?mi)^SET timestamp=(\d{1,12});\s*$`)
	mySlowUse      = regexp.MustCompile(`(?mi)^use ([^;\s]{1,128});\s*$`)
)

// looksLikeMySQLSlowBlock: block header (the Filebeat/CloudWatch message starts with one of these lines).
func looksLikeMySQLSlowBlock(msg string) bool {
	s := strings.TrimLeft(msg, " \t\r\n")
	return (strings.HasPrefix(s, "# Time:") || strings.HasPrefix(s, "# User@Host:")) && strings.Contains(s, "# Query_time:")
}

// parseMySQLSlowBlock converts a slow log block into a measurement row. ok=false: not a block or there is no statistics line.
func parseMySQLSlowBlock(msg string) (RawLog, bool) {
	if !looksLikeMySQLSlowBlock(msg) {
		return RawLog{}, false
	}
	st := mySlowStats.FindStringSubmatch(msg)
	if st == nil {
		return RawLog{}, false
	}
	var raw RawLog
	m := newMetric(MetricMySQLSlow)
	if q := parseFloatField(st[1]); q >= 0 {
		m.DurationMs = q * 1000
	}
	if l := parseFloatField(st[2]); l >= 0 {
		m.LockMs = l * 1000
	}
	m.RowsReturned, m.RowsExamined = parseIntField(st[3]), parseIntField(st[4])
	if st[5] != "" {
		m.RowsAffected = parseIntField(st[5])
	}
	if uh := mySlowUserHost.FindStringSubmatch(msg); uh != nil {
		raw.DbUser = firstNonEmpty(strings.TrimSpace(uh[1]), strings.TrimSpace(uh[2]))
		raw.ClientHostname = strings.TrimSpace(uh[3])
		raw.ClientIp = strings.TrimSpace(uh[4])
		raw.SessionId = uh[5]
	}
	if tm := mySlowTime.FindStringSubmatch(msg); tm != nil {
		if t, ok := parseMySQLSlowTime(tm[1], tm[2]); ok {
			raw.SqlTimestamp = t.UTC().Format("2006-01-02 15:04:05.000")
		}
	}
	if raw.SqlTimestamp == "" {
		if ts := mySlowSetTS.FindStringSubmatch(msg); ts != nil {
			if sec, err := strconv.ParseInt(ts[1], 10, 64); err == nil {
				raw.SqlTimestamp = time.Unix(sec, 0).UTC().Format("2006-01-02 15:04:05.000")
			}
		}
	}
	if u := mySlowUse.FindStringSubmatch(msg); u != nil {
		raw.DbName = strings.Trim(u[1], "`")
	}
	// Statement text: what follows the header ("#"), "use ...;" and "SET timestamp=...;" lines.
	var sqlLines []string
	for _, line := range strings.Split(strings.ReplaceAll(msg, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || mySlowSetTS.MatchString(t) || mySlowUse.MatchString(t) {
			continue
		}
		sqlLines = append(sqlLines, line)
	}
	m.SQLText = strings.TrimSpace(strings.Join(sqlLines, "\n"))
	raw.metric = m
	raw.RequestType, raw.QueryCategory, raw.Verb = "STATEMENT_METRIC", "METRIC", "SLOW_QUERY"
	raw.ServerType, raw.DbProtocol = "MYSQL", "mysql"
	raw.RawPayload = msg
	raw.ResponseTime = strconv.FormatFloat(m.DurationMs, 'f', -1, 64)
	raw.IsParsed = true
	return raw, true
}

// parseMySQLSlowTime: "2026-11-17T10:00:00.123456Z" (8.0), "2026-11-17T10:00:00.123456+03:00", eski "261117 10:00:00" (5.6/MariaDB: iki alan).
func parseMySQLSlowTime(a, b string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, a); err == nil {
			return t, true
		}
	}
	if b != "" {
		if t, err := time.Parse("060102 15:04:05", a+" "+b); err == nil {
			return t, true
		}
		if t, err := time.Parse("060102 15:04:05", strings.TrimSpace(a)+" "+strings.TrimSpace(b)); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// ---- Azure MySQL esnek: MySqlSlowLogs ----

func looksLikeAzureMySQLSlow(obj map[string]any) bool {
	return strings.EqualFold(looseString(obj["category"]), "MySqlSlowLogs")
}

// parseAzureMySQLSlow converts a MySqlSlowLogs record into a measurement row (field names per the Azure documentation; to be verified with a real sample).
func parseAzureMySQLSlow(obj map[string]any) (RawLog, bool) {
	p := azureProps(obj)
	q := parseFloatField(mysqlField(p, "query_time"))
	if q < 0 {
		return RawLog{}, false
	}
	var raw RawLog
	m := newMetric(MetricMySQLSlow)
	m.DurationMs = q * 1000
	if l := parseFloatField(mysqlField(p, "lock_time")); l >= 0 {
		m.LockMs = l * 1000
	}
	if v := mysqlField(p, "rows_sent"); v != "" {
		m.RowsReturned = parseIntField(v)
	}
	if v := mysqlField(p, "rows_examined"); v != "" {
		m.RowsExamined = parseIntField(v)
	}
	m.SQLText = strings.TrimSpace(mysqlField(p, "sql_text"))
	raw.SessionId = firstNonEmpty(mysqlField(p, "thread_id"), mysqlField(p, "connection_id"))
	raw.DbName = mysqlField(p, "db")
	raw.ClientIp = mysqlField(p, "host")
	if uh := mysqlField(p, "user_host"); uh != "" {
		if i := strings.Index(uh, "["); i > 0 {
			raw.DbUser = strings.TrimSpace(uh[:i])
		} else {
			raw.DbUser = strings.TrimSpace(uh)
		}
	}
	if t := mysqlEventTime(firstNonEmpty(mysqlField(p, "start_time"), looseString(obj["time"]))); t != "" {
		raw.SqlTimestamp = t
	}
	raw.ServerHostname = azureResourceName(obj)
	raw.ServiceName = raw.ServerHostname
	raw.metric = m
	raw.RequestType, raw.QueryCategory, raw.Verb = "STATEMENT_METRIC", "METRIC", "SLOW_QUERY"
	raw.ServerType, raw.Vendor, raw.Product, raw.DbProtocol = "MYSQL", "Microsoft", "Azure Database for MySQL", "mysql"
	raw.LogSource = "azure:mysql"
	raw.ResponseTime = strconv.FormatFloat(m.DurationMs, 'f', -1, 64)
	raw.IsParsed = true
	raw.azureNative = true
	return raw, true
}

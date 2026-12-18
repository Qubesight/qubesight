// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"github.com/qubesight/control-plane/internal/db"
	"regexp"
	"strconv"
	"strings"

	"github.com/qubesight/control-plane/internal/cmdclass"
	"github.com/qubesight/control-plane/internal/sensitive"
)

// The Assurance Center's ClickHouse expressions: the operation class (SELECT/INSERT/UPDATE/DELETE/DDL/DCL...), the database
// engine and the asset (server) identity. The same expressions are used both in the summary table (rollup) feed and in the alarm rules;
// so the count on the dashboard and the event the alarm sees stay consistent.

// opClassesNow() are the verb patterns of the operation classes (RE2, in a form to be embedded in a ClickHouse string constant). The order matters; the first match wins.
// The table itself is in internal/cmdclass (the SINGLE source of verb classification; the worker's query_category value derives from there too):
// the Assurance Center's operation class (opClassExpr), the person map and the dashboards'/reports' command class (commandClassExpr, command_class.go)
// derive from it. Besides SQL verbs it recognises MongoDB, Couchbase and session/stream/management commands (TCL/SESSION/PROC/ADMIN).
// When it is changed the summaries stay with the old class: the version marker in command_class.go is incremented and the previous table is frozen there.
// opClassesNow(): the current state of the table (built-in rules + the administrator's command group changes, command_class_custom.go).

// chClassTable: the ClickHouse form of the classification table (backslashes in the patterns are doubled for the string constant).
func chClassTable(rules []cmdclass.Rule) []struct{ class, re string } {
	out := make([]struct{ class, re string }, len(rules))
	for i, r := range rules {
		out[i].class, out[i].re = r.Class, chRE(r.RE())
	}
	return out
}

// chRE: brings an RE2 pattern into a form to be embedded in a single-quoted ClickHouse string constant.
func chRE(re string) string { return strings.ReplaceAll(strings.ReplaceAll(re, `\`, `\\`), `'`, `\'`) }

// sqlFirstWord: the first word of the query text (if there is no verb or the verb is not an operation, the operation is derived from here).
const sqlFirstWord = `extract(sql_query, '^\\s*([A-Za-z_]+)')`

// knownOpExpr is true if v (the upper-case verb expression) is an operation verb (matches any class).
func knownOpExpr(v string) string { return knownOpExprWith(opClassesNow(), v) }

func knownOpExprWith(classes []struct{ class, re string }, v string) string {
	parts := make([]string, len(classes))
	for i, c := range classes {
		parts[i] = "match(" + v + ", '" + c.re + "')"
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

// opVerbOf gives the verb text (upper case) that determines the operation from the base verb expression. If the producer's verb field is not an operation verb
// (such as the MongoDB audit type "authCheck", the Azure SQL action "BATCH COMPLETED") the first word of the command/SQL is looked at:
// "insert crm.customers {...}" -> INSERT, "DELETE FROM customers" -> DELETE. If neither is recognised and the WHOLE statement is a single bare name
// ("q", "sp_who2") this is a procedure call (a call without EXEC in T-SQL): "EXEC Q". Otherwise the old behaviour: the verb, and if none the first word.
func opVerbOf(base string) string { return opVerbOfWith(opClassesNow(), base) }

// sqlLeadWords: the leading word of the query text that determines the operation; if it starts with one of the multi-word phrases in the table ("alter session",
// "set transaction", "begin try") that phrase, otherwise the first word (the same as sqlFirstWord). If the verb field is empty or not an operation the class derives from here; so
// "ALTER SESSION SET ..." is not counted as DDL, "BEGIN TRY" is not counted as TCL (the same result as the worker's text classification).
var sqlLeadWords = func() string {
	var phrases []string
	for _, r := range cmdclass.Rules {
		for _, w := range r.Words {
			if f := strings.Fields(w); len(f) > 1 && regexp.MustCompile(`^[A-Z_ ]+$`).MatchString(w) {
				phrases = append(phrases, strings.Join(f, `\s+`))
			}
		}
	}
	return "extract(sql_query, '" + chRE(`(?i)^\s*((?:`+strings.Join(phrases, "|")+`)\b|[A-Za-z_]+)`) + "')"
}()

// sqlBareCall: if the whole statement is a single bare name that name, otherwise empty (cmdclass.BareCallSQL).
var sqlBareCall = "extract(sql_query, '" + chRE(cmdclass.BareCallSQL) + "')"

// The verb and query text expressions are written once with a single-element array + lambda (the lambda parameter _qs_b/_qs_w/_qs_s): if base (the active verb with GDM_SENTENCE mapping
// on restore rows, ~400 characters) were repeated four times in the text the command class expression would exceed 100 KB and
// approach ClickHouse's query size limit (max_query_size 256 KiB).
func opVerbOfWith(classes []struct{ class, re string }, base string) string {
	return `arrayElement(arrayMap((_qs_b, _qs_w, _qs_s) -> upper(trimBoth(multiIf(` + knownOpExprWith(classes, "upper(trimBoth(_qs_b))") + `, _qs_b, ` +
		knownOpExprWith(classes, "upper(_qs_w)") + `, _qs_w, _qs_s != '', concat('EXEC ', _qs_s), _qs_b != '', _qs_b, _qs_w))), [toString(` + base + `)], [` +
		sqlLeadWords + `], [` + sqlBareCall + `]), 1)`
}

// opClassOf is the operation class of the verb expression (verbExpr); the verb expression appears once in the text (opClassExpr(v) repeats v for every class,
// suitable only for a short column/alias).
func opClassOf(classes []struct{ class, re string }, verbExpr string) string {
	return "arrayElement(arrayMap(_qs_v -> " + opClassExprWith(classes, "_qs_v") + ", [" + verbExpr + "]), 1)"
}

// opVerbExprNow(): the operation verb over the raw verb column (Assurance Center summaries, alarm rules, the person map).
// opVerbExprNow(): the live row's verb expression (with the current table; command_class_custom.go).

// opClassExpr gives the operation class over v (the output of opVerbOf).
func opClassExpr(v string) string { return opClassExprWith(opClassesNow(), v) }

func opClassExprWith(classes []struct{ class, re string }, v string) string {
	var b strings.Builder
	b.WriteString("multiIf(" + v + " = '', 'OTHER', ")
	for _, c := range classes {
		b.WriteString("match(" + v + ", '" + c.re + "'), '" + c.class + "', ")
	}
	b.WriteString("'OTHER')")
	return b.String()
}

// engineExpr: server_type -> normalised database engine name.
const engineExpr = `multiIf(match(upper(server_type), 'MSSQL|MS SQL|SQL SERVER|AZURE SQL'), 'SQLSERVER', match(upper(server_type), 'POSTGRE'), 'POSTGRESQL', ` +
	`match(upper(server_type), 'MYSQL|MARIADB'), 'MYSQL', match(upper(server_type), 'ORACLE'), 'ORACLE', match(upper(server_type), 'MONGO'), 'MONGODB', ` +
	`match(upper(server_type), 'COUCHBASE'), 'COUCHBASE', match(upper(server_type), 'DB2'), 'DB2', match(upper(server_type), 'HANA|SAP'), 'HANA', ` +
	`server_type = '', 'UNKNOWN', upper(server_type))`

// assetExpr: the identity of the monitored database server (IP; if none the host name; if none the source). A local address (127.0.0.1)
// is not an identity: MongoDB audit lines carry the server's local address; so that separate servers do not merge into a single asset.
const assetExpr = `if(server_ip NOT IN ('', '0.0.0.0', 'N/A', '127.0.0.1', '::1', 'localhost'), server_ip, if(server_hostname NOT IN ('', 'N/A'), server_hostname, source))`

const objectsListExpr = `arrayFilter(x -> x != '' AND length(x) <= 200, arrayMap(x -> trimBoth(x), splitByChar(',', objects)))`

// canonObjSQLWhen / canonObjSQL: ClickHouse counterpart of sensitive.CanonicalObject (2.0.111, F6). When isPG holds, a PostgreSQL
// "public.x" becomes "x" (pgaudit DDL lines are schema-qualified, parsed DML names are not); other engines keep the name. The sensitive
// catalog, its access statistics, group scopes, alert scopes and log discovery key objects with this expression. dash_object_access
// itself keeps the logged names (dashboards and "open in report" stay identical to raw reports); sensitive reads go through
// sensAccessFrom.
func canonObjSQLWhen(isPG, obj string) string {
	return "if(" + isPG + ", replaceRegexpOne(" + obj + ", " + chStr(sensitive.PGDefaultSchemaPattern) + ", '\\\\1'), " + obj + ")"
}

func canonObjSQL(engineCol, obj string) string {
	return canonObjSQLWhen(engineCol+" = 'POSTGRESQL'", obj)
}

// sensAccessFrom: dash_object_access with canonical object keys (same columns), for every sensitive-data read.
var sensAccessFrom = `(SELECT d.day AS day, d.asset AS asset, d.engine AS engine, d.db_name AS db_name, ` + canonObjSQL("d.engine", "d.obj") +
	` AS obj, d.db_user AS db_user, d.op AS op, d.events AS events, d.failed AS failed, d.first_ts AS first_ts, d.last_ts AS last_ts FROM dash_object_access AS d)`

// Summary tables (added to the dash_rollup.go DDL list).
var assuranceDashDDL = []string{
	`CREATE TABLE IF NOT EXISTS dash_object_access (
		day Date, asset LowCardinality(String), engine LowCardinality(String), db_name LowCardinality(String), obj String CODEC(ZSTD(3)),
		db_user LowCardinality(String), op LowCardinality(String),
		events SimpleAggregateFunction(sum, UInt64), failed SimpleAggregateFunction(sum, UInt64),
		first_ts SimpleAggregateFunction(min, DateTime64(3)), last_ts SimpleAggregateFunction(max, DateTime64(3))
	) ENGINE = AggregatingMergeTree PARTITION BY toYYYYMM(day) ORDER BY (day, obj, db_name, db_user, op, asset, engine)`,
	`CREATE TABLE IF NOT EXISTS dash_asset_hourly (
		hour DateTime, asset LowCardinality(String), engine LowCardinality(String),
		events SimpleAggregateFunction(sum, UInt64), execs SimpleAggregateFunction(sum, UInt64),
		first_ts SimpleAggregateFunction(min, DateTime64(3)), last_ts SimpleAggregateFunction(max, DateTime64(3)),
		last_received SimpleAggregateFunction(max, DateTime64(3)), live_received SimpleAggregateFunction(max, DateTime64(3))
	) ENGINE = AggregatingMergeTree PARTITION BY toYYYYMM(hour) ORDER BY (asset, engine, hour)`,
	`ALTER TABLE dash_asset_hourly ADD COLUMN IF NOT EXISTS live_received SimpleAggregateFunction(max, DateTime64(3))`,
	// The hourly summary of the activity tuples (DB user x source program x client IP x server IP x service x collector): the excess Guardium
	// activity detector (EE-13) reads from here without scanning the raw table.
	`CREATE TABLE IF NOT EXISTS dash_tuple_hourly (
		hour DateTime, db_user LowCardinality(String), source_program LowCardinality(String), client_ip LowCardinality(String),
		server_ip LowCardinality(String), service_name LowCardinality(String), collector LowCardinality(String),
		events SimpleAggregateFunction(sum, UInt64), execs SimpleAggregateFunction(sum, UInt64), live_events SimpleAggregateFunction(sum, UInt64),
		violations SimpleAggregateFunction(sum, UInt64), failed_logins SimpleAggregateFunction(sum, UInt64), sql_bytes SimpleAggregateFunction(sum, UInt64)
	) ENGINE = AggregatingMergeTree PARTITION BY toYYYYMM(hour) ORDER BY (hour, db_user, source_program, client_ip, server_ip, service_name, collector)
	TTL hour + toIntervalDay(` + strconv.Itoa(dashTupleTTLDays) + `)`,
	// folded / live_folded: the events QubeSight summary rows carry on top of the record count (event_count - 1); real volume = events + folded.
	`ALTER TABLE dash_tuple_hourly ADD COLUMN IF NOT EXISTS folded SimpleAggregateFunction(sum, UInt64)`,
	`ALTER TABLE dash_tuple_hourly ADD COLUMN IF NOT EXISTS live_folded SimpleAggregateFunction(sum, UInt64)`,
	// The cursor of the activity tuple summary (independent of the main summaries' cursor; the backfill can be resumed).
	`CREATE TABLE IF NOT EXISTS dash_tuple_wm (k UInt8, watermark Int64, updated DateTime64(3)) ENGINE = ReplacingMergeTree(updated) ORDER BY k`,
	`CREATE TABLE IF NOT EXISTS qs_sensitive_objects (
		db_name LowCardinality(String), obj String CODEC(ZSTD(3)), level LowCardinality(String), rank UInt8, score UInt8,
		labels Array(String), version UInt64
	) ENGINE = ReplacingMergeTree(version) ORDER BY (db_name, obj)`,
	// The object memberships of the sensitive data groups (a mirror of PostgreSQL qs_group_objects); alarm rules filter the group scope from here.
	`CREATE TABLE IF NOT EXISTS qs_group_objects (
		group_id UInt64, db_name LowCardinality(String), obj String CODEC(ZSTD(3)), active UInt8, version UInt64
	) ENGINE = ReplacingMergeTree(version) ORDER BY (group_id, db_name, obj)`,
	`CREATE TABLE IF NOT EXISTS dash_meta (k String, v String, updated DateTime DEFAULT now()) ENGINE = ReplacingMergeTree(updated) ORDER BY k`,
}

// assuranceRollupSQL are the INSERTs that feed the two new summary tables from the raw rows that match the (cond) condition.
func assuranceRollupSQL(cond string) []string {
	objects := `INSERT INTO dash_object_access
		SELECT toDate(sql_timestamp) AS day, asset, engine, db_name, obj, db_user, op, sum(event_count) AS events,
		       sumIf(event_count, failed) AS failed, min(sql_timestamp) AS first_ts, max(sql_timestamp) AS last_ts
		FROM (
			SELECT sql_timestamp, db_name, db_user, event_count, (succeeded IN ('0','FALSE','false')) AS failed,
			       ` + assetExpr + ` AS asset, ` + engineExpr + ` AS engine, ` + opClassExpr("v") + ` AS op, arrayJoin(objs) AS obj
			FROM (
				SELECT *, ` + opVerbExprNow() + ` AS v, ` + objectsListExpr + ` AS objs
				FROM global_db_activity_logs WHERE ` + cond + ` AND request_type IN ('DB_SQL','DB_ACCESS') AND objects != ''))
		GROUP BY day, asset, engine, db_name, obj, db_user, op`
	assets := `INSERT INTO dash_asset_hourly
		SELECT toStartOfHour(sql_timestamp) AS hour, asset, engine, count() AS events, sum(event_count) AS execs,
		       min(sql_timestamp) AS first_ts, max(sql_timestamp) AS last_ts, max(received_at) AS last_received,
		       maxIf(received_at, NOT startsWith(source, 'restore:') AND NOT ` + db.CWLHistorySourceSQL + `) AS live_received
		FROM (SELECT sql_timestamp, received_at, source, event_count, ` + assetExpr + ` AS asset, ` + engineExpr + ` AS engine
		      FROM global_db_activity_logs WHERE ` + cond + ` AND ` + volumeTypesCond + `)
		WHERE asset != ''
		GROUP BY hour, asset, engine`
	return []string{objects, assets}
}

// tupleRollupSQL is the INSERT that feeds the activity tuple summary from the raw rows that match the (cond) condition. Volume is every row that is recorded
// (this is what fills the Guardium disk): SQL/access, session, exception and policy violation rows. live_events are only live collector rows
// (restore/archive rows do not count as a "burst in the last few hours").
func tupleRollupSQL(cond string) string {
	return `INSERT INTO dash_tuple_hourly (hour, db_user, source_program, client_ip, server_ip, service_name, collector, events, execs, live_events, violations,
		failed_logins, sql_bytes, folded, live_folded)
		SELECT toStartOfHour(sql_timestamp) AS hour, db_user, source_program, client_ip, server_ip, service_name,
		       multiIf(startsWith(source, 'live:'), substring(source, 6), startsWith(source, 'backfill:') AND NOT ` + db.CWLHistorySourceSQL + `, substring(source, 10), '') AS collector,
		       count() AS events, sum(event_count) AS execs, countIf(startsWith(source, 'live:')) AS live_events,
		       countIf(request_type = 'POLICY_VIOLATION' AND severity NOT IN ('', '0')) AS violations,
		       countIf(` + loginFailedRaw(cond) + `) AS failed_logins,
		       sum(length(sql_query)) AS sql_bytes,
		       sumIf(toUInt64(event_count) - 1, ` + qsSummaryCond + `) AS folded,
		       sumIf(toUInt64(event_count) - 1, ` + qsSummaryCond + ` AND startsWith(source, 'live:')) AS live_folded
		FROM global_db_activity_logs
		WHERE ` + cond + ` AND ` + tupleRowsCond + `
		GROUP BY hour, db_user, source_program, client_ip, server_ip, service_name, collector`
}

// volumeTypesCond: the request kinds the asset and activity tuple summaries count (every row that is recorded). tupleRowsCond: the rows the activity tuple
// summary counts. The summary feed and the regular audit (dash_reconcile.go) use the same conditions.
const (
	volumeTypesCond = `request_type IN ('DB_SQL','DB_ACCESS','SESSION_CONNECT','EXCEPTION','POLICY_VIOLATION')`
	tupleRowsCond   = volumeTypesCond + ` AND db_user != ''`
)

// dashTupleTTLDays: the retention period of the activity tuple summary (dash_tuple_hourly). The DDL and the regular audit (days older than this are not audited) read from here.
const dashTupleTTLDays = 120

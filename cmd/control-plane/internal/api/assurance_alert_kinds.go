// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auditoff"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/notify"
	"github.com/qubesight/control-plane/internal/sensitive"
)

// Event-based alarm rules. All of them work on the same "event relation" (evRel): a received_at range
// from the raw table (live evaluation), a past time range (backtest) or a single synthetic event
// (evidence test). So a rule applies the same logic in all three ways with a single SQL definition.

// chStr produces a safe text constant for ClickHouse.
func chStr(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`, "\x00", "")
	return "'" + r.Replace(s) + "'"
}

func chStrList(vals []string) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = chStr(v)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// evRel is an event relation of the form "FROM ... WHERE ..." to whose end " AND condition" can be appended.
type evRel struct{ from string }

// notRestoredCond: rows returning from the archive (restore) (source = "restore:<device>") are BY DEFAULT NOT an alarm source. The archive is the database's real record, but the restored row is written with a NEW
// received_at: the cursor takes it for a new event, the counter of the open alarm for the same event would swell / a closed alarm would reopen / the notification would go again, and an
// old event (<= max_event_age_hours) that is in the archive but was never seen live would produce a "new" alarm. An immediate alarm is produced from rows coming from the live stream; for the archive there are the backtest (historyRel) and the dashboards.
// For installations that work with the archive only (no live stream) the rule parameter include_restored=true also evaluates archive rows (if there is a live stream too, duplicate alarms are born).
// CloudWatch Logs history import rows (source = "backfill:cloudwatch:<name>") are not an alarm source for the same reason (docs/CLOUDWATCH_HISTORY_IMPORT.md
// D3). The backfill:<ip> rows of the Guardium history scan are evaluated as before.
const notRestoredCond = "(NOT startsWith(source, 'restore:') AND NOT " + db.CWLHistorySourceSQL + ")"

// includeRestored: the rule's "include_restored" parameter (default false).
func includeRestored(p map[string]any) bool { return pBool(p, "include_restored", false) }

func chunkRel(lo, hi int64, maxAgeHours int, withRestored bool) evRel {
	cond := fmt.Sprintf("toUnixTimestamp64Milli(received_at) > %d AND toUnixTimestamp64Milli(received_at) <= %d", lo, hi)
	if !withRestored {
		cond += " AND " + notRestoredCond
	}
	if maxAgeHours > 0 {
		cond += fmt.Sprintf(" AND sql_timestamp > now() - toIntervalHour(%d)", maxAgeHours)
	}
	return evRel{from: "global_db_activity_logs WHERE " + cond}
}

func lookbackRel(minutes, maxAgeHours int, withRestored bool) evRel {
	cond := fmt.Sprintf("received_at > now64(3) - toIntervalMinute(%d)", minutes)
	if !withRestored {
		cond += " AND " + notRestoredCond
	}
	if maxAgeHours > 0 {
		cond += fmt.Sprintf(" AND sql_timestamp > now() - toIntervalHour(%d)", maxAgeHours)
	}
	return evRel{from: "global_db_activity_logs WHERE " + cond}
}

func historyRel(from, to time.Time) evRel {
	return evRel{from: fmt.Sprintf("global_db_activity_logs WHERE sql_timestamp >= toDateTime64(%s, 3) AND sql_timestamp < toDateTime64(%s, 3)",
		chStr(from.UTC().Format("2006-01-02 15:04:05")), chStr(to.UTC().Format("2006-01-02 15:04:05")))}
}

// SyntheticEvent is a single event used in the rule test (not written to the database).
type SyntheticEvent struct {
	RequestType string `json:"request_type"`
	DBUser      string `json:"db_user"`
	ClientIP    string `json:"client_ip"`
	Verb        string `json:"verb"`
	SQL         string `json:"sql_query"`
	Objects     string `json:"objects"`
	DBName      string `json:"db_name"`
	ServerType  string `json:"server_type"`
	ServerIP    string `json:"server_ip"`
	Succeeded   string `json:"succeeded"`
	EventCount  int    `json:"event_count"`
	TS          string `json:"timestamp"` // now if empty
	// For the Guardium policy violation (guardium_alert) trial: the rule description, the policy name and the severity (if empty '0' = not a policy alarm).
	RuleDescription string `json:"rule_description"`
	PolicyName      string `json:"policy_name"`
	Severity        string `json:"severity"`
}

func (s SyntheticEvent) rel() evRel {
	if s.RequestType == "" {
		s.RequestType = "DB_SQL"
	}
	if s.Succeeded == "" {
		s.Succeeded = "TRUE"
	}
	if s.EventCount <= 0 {
		s.EventCount = 1
	}
	if s.Severity == "" {
		s.Severity = "0"
	}
	ts := "now64(3)"
	if s.TS != "" {
		if t, ok := parseDashTime(s.TS); ok {
			ts = "toDateTime64(" + chStr(t.Format("2006-01-02 15:04:05")) + ", 3)"
		}
	}
	return evRel{from: fmt.Sprintf(`(SELECT %s AS sql_timestamp, now64(3) AS received_at, %s AS request_type, %s AS db_user, %s AS client_ip, %s AS verb, %s AS sql_query,
		%s AS objects, %s AS db_name, %s AS server_type, %s AS server_ip, '' AS server_hostname, 'synthetic' AS source, '' AS log_source, %s AS succeeded, toUInt32(%d) AS event_count,
		%s AS rule_description, %s AS policy_name, %s AS severity) WHERE 1 = 1`,
		ts, chStr(s.RequestType), chStr(s.DBUser), chStr(s.ClientIP), chStr(s.Verb), chStr(s.SQL), chStr(s.Objects), chStr(s.DBName), chStr(s.ServerType), chStr(s.ServerIP), chStr(s.Succeeded), s.EventCount,
		chStr(s.RuleDescription), chStr(s.PolicyName), chStr(s.Severity))}
}

// relRepeat produces the same synthetic event n times (for threshold/density rules).
func (s SyntheticEvent) relRepeat(n int) evRel {
	base := s.rel().from // "(SELECT ... ) WHERE 1 = 1"
	if n > 1000 {
		n = 1000
	}
	// convert to the form (SELECT cols FROM numbers(n))
	inner := strings.TrimSuffix(base, ") WHERE 1 = 1")
	return evRel{from: inner + " FROM numbers(" + strconv.Itoa(n) + ")) WHERE 1 = 1"}
}

// ---- parameter helpers ----

func pStr(p map[string]any, k, def string) string {
	if v, ok := p[k]; ok {
		if s, ok := v.(string); ok {
			return s
		}
		if v != nil {
			return fmt.Sprint(v)
		}
	}
	return def
}

func pInt(p map[string]any, k string, def int) int {
	switch v := p[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

func pBool(p map[string]any, k string, def bool) bool {
	switch v := p[k].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true")
	}
	return def
}

func pStrs(p map[string]any, k string, def []string) []string {
	switch v := p[k].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, e := range v {
			if s := strings.TrimSpace(fmt.Sprint(e)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		var out []string
		for _, e := range strings.Split(v, ",") {
			if e = strings.TrimSpace(e); e != "" {
				out = append(out, e)
			}
		}
		return out
	}
	return def
}

// ---- common SQL fragments ----

// canonObjsJoin: arrayJoin over an object list with catalog-canonical names (PostgreSQL "public.x" -> "x", see canonObjSQL). The
// mapping is inside the array so the row is expanded once.
func canonObjsJoin(engineCol, objs string) string {
	return "arrayJoin(arrayMap(x -> " + canonObjSQL(engineCol, "x") + ", " + objs + "))"
}

// objectOpInner: an inner query with the operation class computed, expanded to the object (objects -> row).
func objectOpInner(rel evRel, extra string) string {
	return `SELECT db_name, db_user, client_ip, sql_query, sql_timestamp, event_count, succeeded, server_type, ` + assetExpr + ` AS asset, ` + engineExpr + ` AS engine,
		` + opClassExpr("v") + ` AS op, ` + canonObjsJoin("engine", "objs") + ` AS obj
		FROM (SELECT *, ` + opVerbExprNow() + ` AS v, ` + objectsListExpr + ` AS objs FROM ` + rel.from + ` AND request_type IN ('DB_SQL','DB_ACCESS') AND objects != '' ` + extra + `)`
}

// opInner: an inner query with the operation class computed, not requiring an object (e.g. GRANT).
func opInner(rel evRel, extra string) string {
	return `SELECT db_name, db_user, client_ip, sql_query, sql_timestamp, event_count, succeeded, ` + assetExpr + ` AS asset, ` + engineExpr + ` AS engine, ` + opClassExpr("v") + ` AS op
		FROM (SELECT *, ` + opVerbExprNow() + ` AS v FROM ` + rel.from + ` AND request_type IN ('DB_SQL','DB_ACCESS') ` + extra + `)`
}

func notSystemUser(re string) string {
	if strings.TrimSpace(re) == "" {
		return "1 = 1"
	}
	return "NOT match(db_user, " + chStr(re) + ")"
}

func sensitiveFilter(minLevel string) string {
	rank := sensitive.LevelRank(minLevel)
	if rank == 0 {
		rank = sensitive.LevelRank(sensitive.LevelHigh)
	}
	return fmt.Sprintf("(db_name, obj) IN (SELECT db_name, obj FROM qs_sensitive_objects FINAL WHERE rank >= %d)", rank)
}

// alertSQLMaxChars is the maximum length (characters) of the SQL text stored in the alarm and shown in the notification; longer text is truncated and
// the e-mail says "first N characters".
const alertSQLMaxChars = notify.MailSQLMaxChars

// sensitiveScope is the scope of the sensitive object rules: if the rule has "groups" (sensitive data group ids) the object must be a member of one of these
// groups (the level threshold is not applied); otherwise, as before, the catalogue level threshold (min_level, default high).
func sensitiveScope(p map[string]any) string {
	if ids := parseGroupIDs(p); len(ids) > 0 {
		parts := make([]string, len(ids))
		for i, id := range ids {
			parts[i] = strconv.FormatInt(id, 10)
		}
		return "(db_name, obj) IN (SELECT db_name, obj FROM qs_group_objects FINAL WHERE active = 1 AND group_id IN (" + strings.Join(parts, ",") + "))"
	}
	return sensitiveFilter(pStr(p, "min_level", sensitive.LevelHigh))
}

// groupNames are the sensitive data groups the object is a member of (for the alarm field and syslog; empty if there is no service).
func (e *AlertEngine) groupNames(ctx context.Context, dbName, obj string) []string {
	all, _ := e.objectGroups(ctx, nil, dbName, obj)
	return all
}

// objectGroups: all the object's groups (in definition order) and those among them in the rule's scope (the "groups" parameter; the group that triggers the alarm).
func (e *AlertEngine) objectGroups(ctx context.Context, p map[string]any, dbName, obj string) (all, scoped []string) {
	if e.assurance == nil || e.assurance.Sensitive == nil {
		return nil, nil
	}
	want := map[int64]bool{}
	for _, id := range parseGroupIDs(p) {
		want[id] = true
	}
	for _, g := range e.assurance.Sensitive.GroupsForObject(ctx, dbName, obj) {
		all = append(all, g.Name)
		if want[g.ID] {
			scoped = append(scoped, g.Name)
		}
	}
	return all, scoped
}

func inList(col string, vals []string) string {
	if len(vals) == 0 {
		return "1 = 1"
	}
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = chStr(v)
	}
	return col + " IN (" + strings.Join(parts, ",") + ")"
}

// ---- rule kinds ----

func alertKinds() map[string]evaluator {
	k := map[string]evaluator{
		"object_op":       evalObjectOp,
		"priv_change":     evalPrivChange,
		"audit_disable":   evalAuditDisable,
		"login_burst":     evalLoginBurst,
		"guardium_alert":  evalGuardiumAlert,
		"mass_read":       evalMassRead,
		"off_hours":       evalOffHours,
		sensitiveReadKind: evalSensitiveRead,
	}
	for name, fn := range healthKinds() {
		k[name] = fn
	}
	k["source_silence"] = evalSourceSilence
	k["source_cluster_failover"] = evalSourceClusterFailover
	k[entChangeKind] = evalPushedKind // the event is pushed by the entitlement inventory (entitlement_alert.go)
	// State kinds with a condition selection can work with several conditions (params.checks); the old single "check" parameter is valid too.
	k["guardium_health"] = multiCheck(evalGuardiumHealth)
	k["guardium_excessive"] = evalGuardiumExcessive
	k["noise_burst"] = evalNoiseBurst
	k["guardium_archive_gap"] = multiCheck(evalGuardiumArchiveGap)
	k["cold_tier"] = multiCheck(evalColdTier)
	k["report"] = evalReport
	k["change_unapproved"] = evalChangeUnapproved
	k["security_detection"] = evalSecurityDetection
	return k
}

func maxAge(p map[string]any) int { return pInt(p, "max_event_age_hours", 72) }

func relFor(ec evalContext) evRel {
	return chunkRel(ec.Lo, ec.Hi, maxAge(ec.Rule.Params), includeRestored(ec.Rule.Params))
}

// evalObjectOp: the selected operations on a sensitive object (INSERT/UPDATE/DELETE/TRUNCATE/DDL/DCL/SELECT).
func evalObjectOp(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	return e.objectOpOver(ctx, ec.Rule, relFor(ec), ec.Hi)
}

func (e *AlertEngine) objectOpOver(ctx context.Context, rule AlertRule, rel evRel, wm int64) (evalResult, error) {
	p := rule.Params
	ops := pStrs(p, "ops", []string{"DELETE", "TRUNCATE"})
	sysRE := pStr(p, "exclude_users_regex", secSystemRE)
	q := `SELECT db_name, obj, op, db_user, count() AS n, sum(event_count) AS execs, sumIf(event_count, succeeded IN ('0','FALSE','false')) AS failed,
		toString(min(sql_timestamp)), toString(max(sql_timestamp)), any(asset), any(engine), any(substring(sql_query, 1, ` + strconv.Itoa(alertSQLMaxChars) + `)), groupUniqArray(2)(client_ip), groupUniqArray(5)(asset)
		FROM (` + objectOpInner(rel, "") + `)
		WHERE ` + inList("op", ops) + ` AND ` + sensitiveScope(p) + ` AND ` + notSystemUser(sysRE) + `
		GROUP BY db_name, obj, op, db_user ORDER BY execs DESC LIMIT 5000`
	rows, err := e.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return evalResult{}, fmt.Errorf("object_op: %w", err)
	}
	defer rows.Close()
	type agg struct {
		db, obj, op        string
		execs, failed, n   uint64
		users              []map[string]any
		first, last, asset string
		engine, sample     string
		ips                map[string]bool
		assets             map[string]bool
		maxExecs           uint64
	}
	groups := map[string]*agg{}
	var order []string
	for rows.Next() {
		var db, obj, op, user, first, last, asset, engine, sample string
		var n, execs, failed uint64
		var ips, assetList []string
		if err := rows.Scan(&db, &obj, &op, &user, &n, &execs, &failed, &first, &last, &asset, &engine, &sample, &ips, &assetList); err != nil {
			return evalResult{}, err
		}
		key := db + "\x00" + obj + "\x00" + op
		g := groups[key]
		if g == nil {
			g = &agg{db: db, obj: obj, op: op, first: first, last: last, asset: asset, engine: engine, sample: sample, ips: map[string]bool{}, assets: map[string]bool{}}
			groups[key] = g
			order = append(order, key)
		}
		g.n += n
		g.execs += execs
		g.failed += failed
		if first < g.first {
			g.first = first
		}
		if last > g.last {
			g.last = last
		}
		g.users = append(g.users, map[string]any{"user": user, "executions": execs, "failed": failed})
		for _, ip := range ips {
			g.ips[ip] = true
		}
		// The same database/object can be in several assets: the label is not a single example asset but all of them (the alarm search looks at the evidence text).
		for _, as := range assetList {
			g.assets[as] = true
		}
		if execs > g.maxExecs {
			g.maxExecs, g.sample = execs, sample
		}
	}
	if err := rows.Err(); err != nil {
		return evalResult{}, err
	}
	// Catalogue information (level/label/by what) from PostgreSQL
	var res evalResult
	for _, key := range order {
		g := groups[key]
		level, labels, regs, basis := e.catalogInfo(ctx, g.db, g.obj)
		grpNames, scopeNames := e.objectGroups(ctx, p, g.db, g.obj)
		users := make([]string, 0, len(g.users))
		for _, u := range g.users {
			users = append(users, fmt.Sprintf("%v (%v)", u["user"], u["executions"]))
		}
		ips := make([]string, 0, len(g.ips))
		for ip := range g.ips {
			ips = append(ips, ip)
		}
		sort.Strings(ips)
		assets := make([]string, 0, len(g.assets))
		for as := range g.assets {
			assets = append(assets, as)
		}
		sort.Strings(assets)
		if len(assets) > 0 {
			g.asset = assets[0]
		}
		display := g.obj
		if g.db != "" {
			display = g.db + "." + g.obj
		}
		fields := []notify.Field{
			{Name: "Nesne", Value: display}, {Name: "İşlem", Value: g.op}, {Name: "Hassasiyet", Value: level + " " + strings.Join(labels, "/")},
			{Name: "Kullanıcılar", Value: strings.Join(users, ", ")}, {Name: "Yürütme", Value: strconv.FormatUint(g.execs, 10)},
			{Name: "İlk/Son", Value: g.first + " → " + g.last}, {Name: "Varlık", Value: strings.Join(assets, ", ") + " (" + g.engine + ")"},
		}
		if len(ips) > 0 {
			fields = append(fields, notify.Field{Name: "İstemci IP", Value: strings.Join(ips, ", ")})
		}
		if len(scopeNames) > 0 {
			fields = append(fields, notify.Field{Name: "Kapsam", Value: strings.Join(scopeNames, ", ")})
		}
		if len(grpNames) > 0 {
			fields = append(fields, notify.Field{Name: "Grup", Value: strings.Join(grpNames, ", ")})
		}
		res.Matches = append(res.Matches, Match{
			Fingerprint: "object_op|" + g.db + "|" + g.obj + "|" + g.op,
			Title:       fmt.Sprintf("Hassas nesnede %s: %s", g.op, display),
			Summary:     fmt.Sprintf("%d kullanıcı %s nesnesinde %d kez %s yürüttü (%s).", len(g.users), display, g.execs, g.op, strings.Join(labels, "/")),
			TitleEN:     fmt.Sprintf("%s on sensitive object: %s", g.op, display),
			SummaryEN:   fmt.Sprintf("%s ran %s on %s %s (%s).", enCount(len(g.users), "user", "users"), g.op, display, enCount(g.execs, "time", "times"), strings.Join(labels, "/")),
			Count:       int64(g.execs),
			Evidence: map[string]any{"db_name": g.db, "object": g.obj, "operation": g.op, "level": level, "labels": labels, "regulations": regs, "basis": basis,
				"users": g.users, "executions": g.execs, "failed": g.failed, "first_seen": g.first, "last_seen": g.last, "asset": g.asset, "assets": nonNilStrings(assets), "engine": g.engine, "client_ips": ips, "sample_sql": g.sample,
				"groups": nonNilStrings(grpNames), "scope_groups": nonNilStrings(scopeNames)},
			Fields: fields, RawSQL: g.sample,
		})
	}
	res.NewWatermark = wm
	return res, nil
}

// catalogInfo returns an object's catalogue information (empty if not found).
func (e *AlertEngine) catalogInfo(ctx context.Context, dbName, obj string) (level string, labels, regs []string, basis []sensitive.Evidence) {
	level = "-"
	pg := e.pg()
	if pg == nil {
		return
	}
	var lab, reg, bas []byte
	if err := pg.QueryRowContext(ctx, `SELECT level, labels, regulations, basis FROM sensitive_catalog WHERE db_name = $1 AND obj = $2`, dbName, obj).Scan(&level, &lab, &reg, &bas); err != nil {
		return "-", nil, nil, nil
	}
	_ = json.Unmarshal(lab, &labels)
	_ = json.Unmarshal(reg, &regs)
	_ = json.Unmarshal(bas, &basis)
	return
}

// accountChangePattern: account creation/change/deletion statements (CREATE/ALTER/DROP USER|ROLE|LOGIN). In the command class table these are
// DDL (CREATE/ALTER/DROP), so op = 'DCL' alone missed PostgreSQL's "CREATE ROLE x LOGIN PASSWORD ..." (pgaudit ROLE class),
// MySQL's "CREATE USER" and SQL Server's "CREATE LOGIN" statements (2.0.110 AWS RDS/Aurora customer scenario test).
// An RE2 pattern, applied to the start of the upper-cased SQL; it contains no backslash (it goes into the ClickHouse string as it is).
const accountChangePattern = `^(CREATE|ALTER|DROP)[[:space:]]+(USER|ROLE|LOGIN)([^A-Z0-9_]|$)`

// privChangeCond: the row condition of the privilege/account change rule (over the opInner columns).
func privChangeCond() string {
	return "(op = 'DCL' OR match(upper(trimLeft(sql_query)), " + chStr(accountChangePattern) + "))"
}

// evalPrivChange: privilege/account changes (GRANT, REVOKE, CREATE USER ...).
func evalPrivChange(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	return e.privChangeOver(ctx, ec.Rule, relFor(ec), ec.Hi)
}

func (e *AlertEngine) privChangeOver(ctx context.Context, rule AlertRule, rel evRel, wm int64) (evalResult, error) {
	sysRE := pStr(rule.Params, "exclude_users_regex", secSystemRE)
	q := `SELECT db_user, asset, any(engine), count(), sum(event_count), toString(min(sql_timestamp)), toString(max(sql_timestamp)), any(substring(sql_query, 1, ` + strconv.Itoa(alertSQLMaxChars) + `)), groupUniqArray(2)(client_ip)
		FROM (` + opInner(rel, "") + `) WHERE ` + privChangeCond() + ` AND ` + notSystemUser(sysRE) + ` GROUP BY db_user, asset ORDER BY sum(event_count) DESC LIMIT 2000`
	rows, err := e.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return evalResult{}, fmt.Errorf("priv_change: %w", err)
	}
	defer rows.Close()
	var res evalResult
	for rows.Next() {
		var user, asset, engine, first, last, sample string
		var n, execs uint64
		var ips []string
		if err := rows.Scan(&user, &asset, &engine, &n, &execs, &first, &last, &sample, &ips); err != nil {
			return evalResult{}, err
		}
		if user == "" {
			user = "(bilinmeyen)"
		}
		res.Matches = append(res.Matches, Match{
			Fingerprint: "priv_change|" + asset + "|" + user,
			Title:       fmt.Sprintf("Yetki/hesap değişikliği: %s @ %s", user, asset),
			Summary:     fmt.Sprintf("%s kullanıcısı %s üzerinde %d yetki/hesap komutu (GRANT/REVOKE/CREATE USER…) yürüttü.", user, asset, execs),
			TitleEN:     fmt.Sprintf("Privilege/account change: %s @ %s", userEN(user), asset),
			SummaryEN:   fmt.Sprintf("User %s ran %s (GRANT/REVOKE/CREATE USER…) on %s.", userEN(user), enCount(execs, "privilege/account statement", "privilege/account statements"), asset),
			Count:       int64(execs),
			Evidence:    map[string]any{"user": user, "asset": asset, "engine": engine, "statements": n, "executions": execs, "first_seen": first, "last_seen": last, "client_ips": ips, "sample_sql": sample},
			Fields: []notify.Field{{Name: "Kullanıcı", Value: user}, {Name: "Varlık", Value: asset + " (" + engine + ")"}, {Name: "Komut sayısı", Value: strconv.FormatUint(execs, 10)},
				{Name: "İlk/Son", Value: first + " → " + last}, {Name: "İstemci IP", Value: strings.Join(ips, ", ")}},
			RawSQL: sample,
		})
	}
	res.NewWatermark = wm
	return res, rows.Err()
}

// evalAuditDisable: commands that turn off auditing/logging.
func evalAuditDisable(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	return e.auditDisableOver(ctx, ec.Rule, relFor(ec), ec.Hi)
}

func (e *AlertEngine) auditDisableOver(ctx context.Context, rule AlertRule, rel evRel, wm int64) (evalResult, error) {
	sysRE := pStr(rule.Params, "exclude_users_regex", "")
	q := `SELECT asset, engine, db_user, count(), toString(min(sql_timestamp)), toString(max(sql_timestamp)), any(substring(sql_query, 1, ` + strconv.Itoa(alertSQLMaxChars) + `)), groupUniqArray(2)(client_ip)
		FROM (SELECT db_user, client_ip, sql_query, sql_timestamp, ` + assetExpr + ` AS asset, ` + engineExpr + ` AS engine FROM ` + rel.from + `
			AND request_type IN ('DB_SQL','DB_ACCESS') AND multiSearchAnyCaseInsensitive(sql_query, ` + chStrList(auditoff.Keywords()) + `) AND match(sql_query, ` + chStr(auditoff.CombinedPattern()) + `))
		WHERE ` + notSystemUser(sysRE) + ` GROUP BY asset, engine, db_user ORDER BY count() DESC LIMIT 2000`
	rows, err := e.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return evalResult{}, fmt.Errorf("audit_disable: %w", err)
	}
	defer rows.Close()
	var res evalResult
	for rows.Next() {
		var asset, engine, user, first, last, sample string
		var n uint64
		var ips []string
		if err := rows.Scan(&asset, &engine, &user, &n, &first, &last, &sample, &ips); err != nil {
			return evalResult{}, err
		}
		hits := auditoff.Detect(sample)
		what := "Denetim/günlükleme kapatma komutu"
		rulesHit := []string{}
		for _, h := range hits {
			rulesHit = append(rulesHit, h.RuleID)
		}
		if len(hits) > 0 {
			what = hits[0].Title
			if engine == "UNKNOWN" || engine == "" {
				engine = strings.ToUpper(hits[0].Engine)
			}
		}
		if user == "" {
			user = "(bilinmeyen)"
		}
		res.Matches = append(res.Matches, Match{
			Fingerprint: "audit_disable|" + asset,
			Title:       fmt.Sprintf("Denetim kapatma girişimi: %s %s", engine, asset),
			Summary:     fmt.Sprintf("%s: %s — kullanıcı %s, %d komut.", asset, what, user, n),
			TitleEN:     fmt.Sprintf("Attempt to disable auditing: %s %s", engine, asset),
			SummaryEN:   fmt.Sprintf("%s: statement that disables auditing/logging (%s) — user %s, %s.", asset, strings.Join(rulesHit, ", "), userEN(user), enCount(n, "statement", "statements")),
			Count:       int64(n),
			Evidence:    map[string]any{"asset": asset, "engine": engine, "user": user, "statements": n, "matched_rules": rulesHit, "what": what, "first_seen": first, "last_seen": last, "client_ips": ips, "sample_sql": sample},
			Fields: []notify.Field{{Name: "Varlık", Value: asset + " (" + engine + ")"}, {Name: "Kullanıcı", Value: user}, {Name: "Tespit", Value: what, ValueEN: "statement that disables auditing/logging (" + strings.Join(rulesHit, ", ") + ")"},
				{Name: "İlk/Son", Value: first + " → " + last}, {Name: "İstemci IP", Value: strings.Join(ips, ", ")}},
			RawSQL: sample,
		})
	}
	res.NewWatermark = wm
	return res, rows.Err()
}

// evalLoginBurst: many failed logins in a short time (brute force).
func evalLoginBurst(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	p := ec.Rule.Params
	minutes, threshold := pInt(p, "window_minutes", 10), pInt(p, "threshold", 5)
	rel := lookbackRel(minutes, maxAge(p), includeRestored(p))
	return e.loginBurstGrouped(ctx, rel, threshold, minutes, ec.Hi, false, ec.Lo)
}

func (e *AlertEngine) loginBurstBucketed(ctx context.Context, rule AlertRule, rel evRel, threshold, minutes int) (evalResult, error) {
	return e.loginBurstGrouped(ctx, rel, threshold, minutes, 0, true, 0)
}

func (e *AlertEngine) loginBurstOver(ctx context.Context, rule AlertRule, rel evRel, threshold, minutes int, wm int64) (evalResult, error) {
	return e.loginBurstGrouped(ctx, rel, threshold, minutes, wm, false, 0)
}

// freshCount: the number of failed logins in the received_at range (lo, hi] (the new rows of this evaluation round); if lo = 0, all of them.
// A row that arrives after hi is not counted in this round: it falls into the next round's (lo = this hi) range, so it is not added twice.
func freshCount(lo, hi int64) string {
	if lo <= 0 {
		return "count()"
	}
	cond := "toUnixTimestamp64Milli(received_at) > " + strconv.FormatInt(lo, 10)
	if hi > lo {
		cond += " AND toUnixTimestamp64Milli(received_at) <= " + strconv.FormatInt(hi, 10)
	}
	return "countIf(" + cond + ")"
}

// loginBurstSQL: failed login counts per user + client (+ time in the bucket), broken down by asset/engine/ingest kind (kind: "das" = Database Activity Streams,
// "log" = other). The alarm fingerprint (login_burst|user|client) has no server; servers and ingest methods are merged on the Go side
// (loginBurstMerge). nhi: the count including hi (this round's upper bound, received_at), nlo: the count including lo; both inside the window. The threshold pre-filter is only necessary
// (total >= threshold); the exact decision is made after the merge.
func loginBurstSQL(from string, bucketMinutes int, freshLo, wm int64, threshold int) string {
	bkt := "'' AS bkt"
	if bucketMinutes > 0 {
		bkt = fmt.Sprintf("toString(toStartOfInterval(sql_timestamp, INTERVAL %d MINUTE)) AS bkt", bucketMinutes)
	}
	// In a live round (freshLo > 0) nhi is ALWAYS up to hi (wm); including wm == freshLo (the rule's first round: lo = hi = bound). Previously it was limited only
	// when wm > freshLo: in the first round an attempt that arrived after bound both entered the opening count and was added again in the next round's (lo, hi] range
	// (evidence 3 / event_count 4, 2.0.139 lab round 4, O3).
	hi := "count()"
	if freshLo > 0 && wm > 0 {
		hi = "countIf(toUnixTimestamp64Milli(received_at) <= " + strconv.FormatInt(wm, 10) + ")"
	}
	lo := "toUInt64(0)"
	if freshLo > 0 {
		lo = "countIf(toUnixTimestamp64Milli(received_at) <= " + strconv.FormatInt(freshLo, 10) + ")"
	}
	inner := `SELECT db_user, client_ip, sql_timestamp, received_at, ` + assetExpr + ` AS asset, ` + engineExpr + ` AS engine,
		if(startsWith(log_source, 'aws-das:'), 'das', 'log') AS kind, ` + bkt + ` FROM ` + from + `
		AND request_type = 'SESSION_CONNECT' AND succeeded IN ('0','FALSE','false')`
	return `SELECT db_user, client_ip, bkt, asset, engine, kind, ` + hi + ` AS nhi, ` + lo + ` AS nlo, toString(min(sql_timestamp)), toString(max(sql_timestamp))
		FROM (` + inner + `)
		WHERE (db_user, client_ip, bkt) IN (SELECT db_user, client_ip, bkt FROM (` + inner + `) GROUP BY db_user, client_ip, bkt HAVING count() >= ` + strconv.Itoa(threshold) + `)
		GROUP BY db_user, client_ip, bkt, asset, engine, kind LIMIT 200000`
}

// loginBurstRow: a row of loginBurstSQL.
type loginBurstRow struct {
	user, ip, bkt, asset, engine, kind, first, last string
	nhi, nlo                                        uint64
}

type loginBurstGroup struct {
	user, ip, first, last string
	total, added          uint64
	assets                []string
}

// loginBurstMerge folds the rows into user+client(+bucket) groups. If the same server (identity: for Aurora the cluster name, including the DAS resource id/instance name/writer
// IP, see resolveDASCluster) is seen by two ingest methods (CloudWatch log + Activity Streams) the attempt is NOT counted TWICE: per server the LARGEST of the
// methods is taken (both see every attempt), the servers are summed. Added = total up to hi - total up to lo (the same rule is applied twice):
// a row arriving later (CloudWatch lags ~1 min) is added only once in the next round. If cluster is nil the identity is the asset.
func loginBurstMerge(rows []loginBurstRow, cluster map[string]string, threshold int) []loginBurstGroup {
	type ident struct{ hi, lo map[string]uint64 }
	type acc struct {
		user, ip, first, last string
		ids                   map[string]*ident
	}
	groups := map[string]*acc{}
	for _, r := range rows {
		k := r.user + "\x00" + r.ip + "\x00" + r.bkt
		g := groups[k]
		if g == nil {
			g = &acc{user: r.user, ip: r.ip, first: r.first, last: r.last, ids: map[string]*ident{}}
			groups[k] = g
		}
		id := r.asset
		if c := resolveDASCluster(cluster, r.engine, r.asset); c != "" {
			id = c
		}
		x := g.ids[id]
		if x == nil {
			x = &ident{hi: map[string]uint64{}, lo: map[string]uint64{}}
			g.ids[id] = x
		}
		x.hi[r.kind] += r.nhi
		x.lo[r.kind] += r.nlo
		if r.first < g.first {
			g.first = r.first
		}
		if r.last > g.last {
			g.last = r.last
		}
	}
	maxOf := func(m map[string]uint64) (v uint64) {
		for _, n := range m {
			if n > v {
				v = n
			}
		}
		return v
	}
	var out []loginBurstGroup
	for _, g := range groups {
		o := loginBurstGroup{user: g.user, ip: g.ip, first: g.first, last: g.last}
		var lo uint64
		for id, x := range g.ids {
			if h := maxOf(x.hi); h > 0 {
				o.total += h
				lo += maxOf(x.lo)
				o.assets = append(o.assets, id)
			}
		}
		if o.total < uint64(threshold) || o.total <= lo {
			continue
		}
		o.added = o.total - lo
		sort.Strings(o.assets)
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].total != out[j].total {
			return out[i].total > out[j].total
		}
		return out[i].user+out[i].ip < out[j].user+out[j].ip
	})
	if len(out) > 2000 {
		out = out[:2000]
	}
	return out
}

// loginBurstGrouped: the user+client groups exceeding the threshold within the window (lookback). If freshLo > 0 (a live evaluation round) only the groups that have a
// failed login that is new in this round (received_at (lo, hi]) match, and only the NEW attempts are added to the alarm counter. Previously every round
// recounted the whole window and added it to the counter: 12 failed logins appeared as 36 in the open alarm (2.0.110 AWS RDS/Aurora test). The opening count is also
// up to hi: a row arriving after hi entered both the opening and the next round's added count and doubled (12 evidence / 16 event_count, 2.0.112 H9).
func (e *AlertEngine) loginBurstGrouped(ctx context.Context, rel evRel, threshold, minutes int, wm int64, bucketed bool, freshLo int64) (evalResult, error) {
	bm := 0
	if bucketed {
		bm = minutes
	}
	q := loginBurstSQL(rel.from, bm, freshLo, wm, threshold)
	qr, err := e.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return evalResult{}, fmt.Errorf("login_burst: %w", err)
	}
	defer qr.Close()
	var data []loginBurstRow
	for qr.Next() {
		var r loginBurstRow
		if err := qr.Scan(&r.user, &r.ip, &r.bkt, &r.asset, &r.engine, &r.kind, &r.nhi, &r.nlo, &r.first, &r.last); err != nil {
			return evalResult{}, err
		}
		data = append(data, r)
	}
	if err := qr.Err(); err != nil {
		return evalResult{}, err
	}
	var cl map[string]string
	for _, r := range data {
		if r.kind == "das" {
			cl = dasClusterMap(ctx, e.gm.Repo.Conn, license.MonitoredWindowDays)
			break
		}
	}
	var res evalResult
	for _, g := range loginBurstMerge(data, cl, threshold) {
		user, ip, first, last, n := g.user, g.ip, g.first, g.last, g.total
		assets := g.assets
		asset := strings.Join(assets, ", ")
		added := n // backtest / preview (freshLo = 0): the whole window
		if freshLo > 0 {
			added = g.added
		}
		if user == "" {
			user = "(bilinmeyen)"
		}
		res.Matches = append(res.Matches, Match{
			Fingerprint: "login_burst|" + user + "|" + ip,
			Title:       fmt.Sprintf("Başarısız giriş yoğunluğu: %s ← %s", user, ip),
			Summary:     fmt.Sprintf("%s kullanıcısı için %s adresinden son %d dakikada %d başarısız giriş denemesi.", user, ip, minutes, n),
			TitleEN:     fmt.Sprintf("Failed login burst: %s ← %s", userEN(user), ip),
			SummaryEN:   fmt.Sprintf("%d failed login attempts for user %s from %s in the last %d minutes.", n, userEN(user), ip, minutes),
			Count:       int64(added), OpenCount: int64(n), // at opening the total in the evidence; only new attempts are added to an open alarm
			Evidence: map[string]any{"user": user, "client_ip": ip, "asset": asset, "assets": assets, "failed_logins": n, "window_minutes": minutes, "first_seen": first, "last_seen": last},
			Fields:   []notify.Field{{Name: "Kullanıcı", Value: user}, {Name: "İstemci IP", Value: ip}, {Name: "Varlık", Value: asset}, {Name: "Başarısız giriş", Value: strconv.FormatUint(n, 10)}, {Name: "İlk/Son", Value: first + " → " + last}},
		})
	}
	res.NewWatermark = wm
	return res, nil
}

// evalGuardiumAlert: Guardium policy alarms (severity > 0).
func evalGuardiumAlert(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	return e.guardiumAlertOver(ctx, ec.Rule, relFor(ec), ec.Hi)
}

func (e *AlertEngine) guardiumAlertOver(ctx context.Context, rule AlertRule, rel evRel, wm int64) (evalResult, error) {
	q := `SELECT rule_description, policy_name, severity, count(), uniqExact(db_user), toString(max(sql_timestamp)), any(substring(sql_query, 1, ` + strconv.Itoa(alertSQLMaxChars) + `)), any(` + assetExpr + `), any(db_user), groupUniqArray(5)(` + assetExpr + `), groupUniqArray(5)(db_user)
		FROM ` + rel.from + ` AND request_type = 'POLICY_VIOLATION' AND severity NOT IN ('', '0') GROUP BY rule_description, policy_name, severity ORDER BY count() DESC LIMIT 2000`
	rows, err := e.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return evalResult{}, fmt.Errorf("guardium_alert: %w", err)
	}
	defer rows.Close()
	var res evalResult
	for rows.Next() {
		var rd, policy, sev, last, sample, asset, user string
		var assetList, userList []string
		var n, users uint64
		if err := rows.Scan(&rd, &policy, &sev, &n, &users, &last, &sample, &asset, &user, &assetList, &userList); err != nil {
			return evalResult{}, err
		}
		sort.Strings(assetList)
		sort.Strings(userList)
		if len(assetList) > 0 {
			asset = assetList[0]
		}
		mapped := "medium"
		if v, _ := strconv.Atoi(sev); v >= 10 {
			mapped = "high"
		}
		res.Matches = append(res.Matches, Match{
			Fingerprint: "guardium_alert|" + rd + "|" + policy,
			Title:       "Guardium politika alarmı: " + rd,
			Summary:     fmt.Sprintf("Guardium kuralı %q (%s) %s olay üretti, %s kullanıcı.", rd, policy, nTR(int64(n)), nTR(int64(users))),
			TitleEN:     "Guardium policy alert: " + rd,
			SummaryEN:   fmt.Sprintf("Guardium rule %q (%s) produced %s from %s.", rd, policy, enCount(n, "event", "events"), enCount(users, "user", "users")),
			Count:       int64(n), Severity: mapped,
			Evidence: map[string]any{"rule": rd, "policy": policy, "guardium_severity": sev, "events": n, "users": users, "last_seen": last, "asset": asset, "assets": nonNilStrings(assetList), "sample_user": user, "sample_users": nonNilStrings(userList), "sample_sql": sample},
			Fields:   []notify.Field{{Name: "Guardium kuralı", Value: rd}, {Name: "Politika", Value: policy}, {Name: "Olay", Value: strconv.FormatUint(n, 10)}, {Name: "Son", Value: last}},
			RawSQL:   sample,
		})
	}
	res.NewWatermark = wm
	return res, rows.Err()
}

// evalMassRead: unusual bulk reads from sensitive objects.
func evalMassRead(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	p := ec.Rule.Params
	minutes := pInt(p, "window_minutes", 10)
	return e.massReadOver(ctx, ec.Rule, lookbackRel(minutes, maxAge(p), includeRestored(p)), pInt(p, "threshold", 1000), minutes, ec.Hi)
}

func (e *AlertEngine) massReadBucketed(ctx context.Context, rule AlertRule, rel evRel, threshold, minutes int) (evalResult, error) {
	return e.massReadGrouped(ctx, rule, rel, threshold, minutes, 0, true)
}

func (e *AlertEngine) massReadOver(ctx context.Context, rule AlertRule, rel evRel, threshold, minutes int, wm int64) (evalResult, error) {
	return e.massReadGrouped(ctx, rule, rel, threshold, minutes, wm, false)
}

func (e *AlertEngine) massReadGrouped(ctx context.Context, rule AlertRule, rel evRel, threshold, minutes int, wm int64, bucketed bool) (evalResult, error) {
	p := rule.Params
	bkt, bktGroup := "", ""
	if bucketed {
		bkt = fmt.Sprintf(", toStartOfInterval(sql_timestamp, INTERVAL %d MINUTE) AS bkt", minutes)
		bktGroup = ", bkt"
	}
	sysRE := pStr(p, "exclude_users_regex", secSystemRE)
	q := `SELECT db_user, asset, sum(event_count) AS execs, uniqExact(db_name, obj), toString(min(sql_timestamp)), toString(max(sql_timestamp)), groupUniqArray(5)(obj), any(engine)
		FROM (SELECT *` + bkt + ` FROM (` + objectOpInner(rel, "") + `)) WHERE op = 'SELECT' AND ` + sensitiveScope(p) + ` AND ` + notSystemUser(sysRE) + `
		GROUP BY db_user, asset` + bktGroup + ` HAVING execs >= ` + strconv.Itoa(threshold) + ` ORDER BY execs DESC LIMIT 2000`
	rows, err := e.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return evalResult{}, fmt.Errorf("mass_read: %w", err)
	}
	defer rows.Close()
	var res evalResult
	for rows.Next() {
		var user, asset, first, last, engine string
		var execs, objs uint64
		var sample []string
		if err := rows.Scan(&user, &asset, &execs, &objs, &first, &last, &sample, &engine); err != nil {
			return evalResult{}, err
		}
		if user == "" {
			user = "(bilinmeyen)"
		}
		res.Matches = append(res.Matches, Match{
			Fingerprint: "mass_read|" + asset + "|" + user,
			Title:       fmt.Sprintf("Hassas verilerde toplu okuma: %s @ %s", user, asset),
			Summary:     fmt.Sprintf("%s kullanıcısı son %d dakikada %d hassas nesneden %d okuma yürüttü (eşik %d).", user, minutes, objs, execs, threshold),
			TitleEN:     fmt.Sprintf("Mass read of sensitive data: %s @ %s", userEN(user), asset),
			SummaryEN:   fmt.Sprintf("User %s ran %s on %s in the last %d minutes (threshold %d).", userEN(user), enCount(execs, "read", "reads"), enCount(objs, "sensitive object", "sensitive objects"), minutes, threshold),
			Count:       int64(execs),
			Evidence:    map[string]any{"user": user, "asset": asset, "engine": engine, "executions": execs, "objects": objs, "sample_objects": sample, "window_minutes": minutes, "threshold": threshold, "first_seen": first, "last_seen": last},
			Fields:      []notify.Field{{Name: "Kullanıcı", Value: user}, {Name: "Varlık", Value: asset + " (" + engine + ")"}, {Name: "Okuma", Value: strconv.FormatUint(execs, 10)}, {Name: "Nesneler", Value: strings.Join(sample, ", ")}},
		})
	}
	res.NewWatermark = wm
	return res, rows.Err()
}

// evalOffHours: off-hours access to sensitive objects.
func evalOffHours(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	return e.offHoursOver(ctx, ec.Rule, relFor(ec), ec.Hi)
}

func (e *AlertEngine) offHoursOver(ctx context.Context, rule AlertRule, rel evRel, wm int64) (evalResult, error) {
	p := rule.Params
	start, end := pInt(p, "start_hour", 8), pInt(p, "end_hour", 19)
	weekdaysOnly := pBool(p, "weekdays_only", true)
	tz := pStr(p, "timezone", "")
	if tz == "" {
		tz = db.DisplayZone()
	}
	ops := pStrs(p, "ops", []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "DDL", "DCL"})
	sysRE := pStr(p, "exclude_users_regex", secSystemRE)
	local := "toTimeZone(sql_timestamp, " + chStr(tz) + ")"
	offCond := fmt.Sprintf("(toHour(%s) < %d OR toHour(%s) >= %d)", local, start, local, end)
	if weekdaysOnly {
		offCond = fmt.Sprintf("(%s OR %s > 5)", offCond, chDowLocal("sql_timestamp", chStr(tz)))
	}
	q := `SELECT db_user, db_name, obj, any(asset), any(engine), count(), sum(event_count), toString(min(sql_timestamp)), toString(max(sql_timestamp)), groupUniqArray(4)(op), groupUniqArray(5)(asset)
		FROM (` + objectOpInner(rel, "") + `) WHERE ` + offCond + ` AND ` + inList("op", ops) + ` AND ` + sensitiveScope(p) + ` AND ` + notSystemUser(sysRE) + `
		GROUP BY db_user, db_name, obj ORDER BY sum(event_count) DESC LIMIT 2000`
	rows, err := e.gm.Repo.Conn.Query(ctx, q)
	if err != nil {
		return evalResult{}, fmt.Errorf("off_hours: %w", err)
	}
	defer rows.Close()
	var res evalResult
	for rows.Next() {
		var user, dbn, obj, asset, engine, first, last string
		var n, execs uint64
		var opsSeen, assetList []string
		if err := rows.Scan(&user, &dbn, &obj, &asset, &engine, &n, &execs, &first, &last, &opsSeen, &assetList); err != nil {
			return evalResult{}, err
		}
		sort.Strings(assetList)
		if len(assetList) > 0 {
			asset = assetList[0]
		}
		if user == "" {
			user = "(bilinmeyen)"
		}
		sort.Strings(opsSeen)
		display := obj
		if dbn != "" {
			display = dbn + "." + obj
		}
		grpNames, scopeNames := e.objectGroups(ctx, p, dbn, obj)
		ohFields := []notify.Field{{Name: "Kullanıcı", Value: user}, {Name: "Nesne", Value: display}, {Name: "İşlemler", Value: strings.Join(opsSeen, ", ")}, {Name: "Yürütme", Value: strconv.FormatUint(execs, 10)}, {Name: "İlk/Son", Value: first + " → " + last}}
		if len(scopeNames) > 0 {
			ohFields = append(ohFields, notify.Field{Name: "Kapsam", Value: strings.Join(scopeNames, ", ")})
		}
		if len(grpNames) > 0 {
			ohFields = append(ohFields, notify.Field{Name: "Grup", Value: strings.Join(grpNames, ", ")})
		}
		res.Matches = append(res.Matches, Match{
			Fingerprint: "off_hours|" + user + "|" + dbn + "|" + obj,
			Title:       fmt.Sprintf("Mesai dışı hassas erişim: %s → %s", user, display),
			Summary:     fmt.Sprintf("%s mesai dışında (%02d:00-%02d:00 dışı) %s nesnesine %d kez eriştti (%s).", user, start, end, display, execs, strings.Join(opsSeen, "/")),
			TitleEN:     fmt.Sprintf("Off-hours sensitive access: %s → %s", userEN(user), display),
			SummaryEN:   fmt.Sprintf("%s accessed %s %s outside business hours (outside %02d:00-%02d:00) (%s).", userEN(user), display, enCount(execs, "time", "times"), start, end, strings.Join(opsSeen, "/")),
			Count:       int64(execs),
			Evidence:    map[string]any{"user": user, "db_name": dbn, "object": obj, "asset": asset, "assets": nonNilStrings(assetList), "engine": engine, "executions": execs, "operations": opsSeen, "business_hours": fmt.Sprintf("%02d-%02d", start, end), "timezone": tz, "first_seen": first, "last_seen": last, "groups": nonNilStrings(grpNames), "scope_groups": nonNilStrings(scopeNames)},
			Fields:      ohFields,
		})
	}
	res.NewWatermark = wm
	return res, rows.Err()
}

// validateRuleParams validates the rule parameters.
func validateRuleParams(r AlertRule) error {
	p := r.Params
	switch r.Kind {
	case "object_op":
		for _, op := range pStrs(p, "ops", []string{"DELETE"}) {
			switch strings.ToUpper(op) {
			case "SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "DDL", "DCL", "EXEC":
			default:
				return fmt.Errorf("geçersiz işlem: %s", op)
			}
		}
		fallthrough
	case "mass_read", "off_hours", sensitiveReadKind:
		switch pStr(p, "min_level", sensitive.LevelHigh) {
		case sensitive.LevelCritical, sensitive.LevelHigh, sensitive.LevelMedium, sensitive.LevelLow:
		default:
			return errors.New("min_level critical|high|medium|low olmalı")
		}
		if raw, ok := p["groups"]; ok && raw != nil {
			ids := parseGroupIDs(p)
			if n := len(groupParamItems(raw)); n != len(ids) {
				return errors.New("groups yalnız hassas veri grubu kimliklerinden (sayı) oluşmalı")
			}
			if len(ids) > 50 {
				return errors.New("bir kurala en çok 50 grup")
			}
		}
	case "login_burst":
		if pInt(p, "threshold", 5) < 2 || pInt(p, "window_minutes", 10) < 1 {
			return errors.New("threshold >= 2 ve window_minutes >= 1 olmalı")
		}
	}
	if r.Kind == "off_hours" {
		s, e := pInt(p, "start_hour", 8), pInt(p, "end_hour", 19)
		if s < 0 || s > 23 || e < 1 || e > 24 || s >= e {
			return errors.New("mesai saatleri geçersiz (0-23 / 1-24, başlangıç < bitiş)")
		}
	}
	if r.Kind == "mass_read" && pInt(p, "threshold", 1000) < 1 {
		return errors.New("threshold >= 1 olmalı")
	}
	if r.Kind == sensitiveReadKind {
		if pInt(p, "threshold", sensitiveReadDefThreshold) < 1 || pInt(p, "window_minutes", sensitiveReadDefWindow) < 1 || pInt(p, "window_minutes", sensitiveReadDefWindow) > 1440 {
			return errors.New("threshold >= 1 ve window_minutes 1-1440 olmalı")
		}
		if n := pInt(p, "max_alerts_per_day", sensitiveReadDefDayCap); n < 1 || n > sensitiveReadMaxDayCap {
			return errors.New("max_alerts_per_day 1-10000 olmalı")
		}
	}
	if r.Kind == "guardium_excessive" {
		if err := ignoreDetectParamsOf(p).validate(); err != nil {
			return err
		}
	}
	if re := pStr(p, "exclude_users_regex", ""); re != "" {
		if _, err := compileGoRegexp(re); err != nil {
			return fmt.Errorf("exclude_users_regex geçersiz: %w", err)
		}
	}
	return nil
}

var _ = sql.ErrNoRows

// evalGuardiumExcessive: excessive Guardium activity (a state rule; a notification with a suggestion + action link). Detail: guardium_ignore_detect.go.
func evalGuardiumExcessive(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	if e.assurance == nil || e.assurance.Ignore == nil {
		return evalResult{Stateful: true}, nil
	}
	return e.assurance.Ignore.evaluate(ctx, ec)
}

// groupParamItems is for finding the raw item count of the "groups" parameter (so that an invalid item is not silently dropped).
func groupParamItems(raw any) []any {
	switch x := raw.(type) {
	case []any:
		return x
	case []string:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = v
		}
		return out
	case []int64:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = v
		}
		return out
	}
	return []any{raw}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Security dashboard: each detection is both counted and opened as an event list from a single source (the detector definition);
// so the number on the screen and the "review the events" list use the same condition.
//
// To reduce false positives:
//   - Pattern detections are searched only in SQL events (DB_SQL, DB_ACCESS); the POLICY_VIOLATION /
//     EXCEPTION copies of the same statement are not counted separately.
//   - System/monitoring accounts (NT SERVICE\*, NT AUTHORITY\*, SQLGUARD, GUARDIUM) are excluded by default;
//     the number of excluded events is shown on the screen and can be switched on and off.
//   - Not operations that are ordinary on their own (a single GRANT, UNION SELECT, reading information_schema)
//     but attack-specific signatures and behaviour thresholds are searched.
//   - Guardium's own policy alarms (POLICY_VIOLATION) are given separately as evidence.

const (
	secSQLScope  = "request_type IN ('DB_SQL','DB_ACCESS')"
	secFailed    = "succeeded IN ('0','FALSE','false')"
	secSystemRE  = `(?i)^(NT (SERVICE|AUTHORITY)\\|SQLGUARD$|GUARDIUM$)`
	secBurstSize = 5 // the same client IP (and known user), at least this many failed logins in 10 minutes
)

// sqlHint: a cheap substring pre-filter before the regex (eliminates most rows).
var secHints = []string{
	"information_schema", "sys.", "pg_catalog", "sqlite_master", "@@version", "union", " or ", "admin'",
	"load_file", "openrowset", "xp_cmdshell", "sp_oacreate", "outfile", "infile", "dbms_java", "/bin/", "; rm", "; wget", "; curl",
	"sleep", "benchmark", "waitfor", "script", "javascript:", "onerror", "onload", "dumpfile", ";rm", ";wget", ";curl", "or'", "'or",
	"delete", "update", "truncate", "drop", "grant", "create", "alter", "sp_add", "show ",
}

type secQB struct{ args []any }

func (q *secQB) re(col, pattern string) string {
	q.args = append(q.args, pattern)
	return "match(" + col + ", ?)"
}

type secDetector struct {
	Key, Label, Desc, Basis, Severity, Note string
	// pred produces the candidate row condition. The system account exclusion is added by the caller.
	pred func(q *secQB, win string) string
}

// unionConstPattern: the typical UNION form of injection: the first column is a constant without an alias (NULL or a number) followed by another column, a comment or
// the end of the statement ("UNION SELECT 1,2,3", "UNION SELECT NULL, username FROM users", "UNION SELECT NULL--"). Management tools' constants with an alias such as "UNION ALL SELECT 2 AS
// name, ..." and existence checks like "UNION SELECT 1 FROM sys.database_principals" are not counted (2.0.80 lab: SQL Server
// I/O statistics and permission queries were counted as "data extraction").
const unionConstPattern = `UNION\s+(ALL\s+)?SELECT\s+(NULL|\d+)\s*(,|--|#|/\*|;|$)`

var securityDetectors = []secDetector{
	{Key: "brute_force", Label: "Brute Force Attack", Basis: "behavior", Severity: "high",
		Desc: "Aynı istemci IP'sinden (ve aynı kullanıcıdan; kullanıcı bilinmiyorsa yalnız IP'den) 10 dakika içinde 5 veya daha fazla başarısız veritabanı girişi",
		Note: "Tek tek başarısız girişler sayılmaz; kısa sürede yoğunlaşan denemeler sayılır.",
		// The dashboard and the event list use the hit table (secBurstSet); this raw table counterpart is the same definition.
		pred: func(q *secQB, win string) string {
			return fmt.Sprintf(`%s AND (%s, client_ip, toStartOfInterval(sql_timestamp, INTERVAL 10 MINUTE)) IN (
				SELECT %s, client_ip, toStartOfInterval(sql_timestamp, INTERVAL 10 MINUTE) FROM global_db_activity_logs
				WHERE %s AND %s GROUP BY 1, 2, 3 HAVING uniqExact(log_id) >= %d)`,
				loginFailedRaw(win), loginUserKey("db_user"), loginUserKey("db_user"), win, loginFailedRaw(win), secBurstSize)
		}},
	{Key: "sqli_probing", Label: "SQL Injection - Probing", Basis: "pattern", Severity: "medium",
		Desc: "Meta veri keşfi yapıp hata üreten veya enjeksiyon kalıbı (tırnak kırma, UNION) içeren ifadeler",
		Note: "Yönetim araçlarının normal meta veri sorguları sayılmaz; yalnız başarısız olan ya da enjeksiyon izi taşıyanlar.",
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND " + q.re("sql_query", `(?i)(information_schema|sys\.(databases|tables|objects|columns)|pg_catalog|sqlite_master|@@version|SHOW\s+(TABLES|DATABASES|COLUMNS))`) +
				" AND (" + secFailed + " OR " + q.re("sql_query", `(?i)(`+unionConstPattern+`|'\s*(--|#)\s*$|'\s*(OR|AND)\s+\d+\s*=\s*\d+)`) + ")"
		}},
	{Key: "sqli_exploitation", Label: "SQL Injection - Exploitation", Basis: "pattern", Severity: "high",
		Desc: "Totoloji (OR 1=1), kimlik doğrulama atlatma ve yığılmış sorgu kalıpları",
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND " + q.re("sql_query", `(?i)(\bOR\s+(1\s*=\s*1|'1'\s*=\s*'1'|'a'\s*=\s*'a'|true)\b|'\s*OR\s*'[^']*'\s*=\s*'|admin'\s*(--|#)|'\s*;\s*(DROP|SHUTDOWN)\b)`)
		}},
	{Key: "sqli_data", Label: "SQL Injection - Data Access", Basis: "pattern", Severity: "high",
		Desc: "Sabit/NULL sütunlu UNION SELECT, sürüm/kullanıcı sızdırma, LOAD_FILE, OPENROWSET",
		Note: "Sıradan UNION SELECT sorguları sayılmaz; yalnız enjeksiyonun tipik NULL/sayı sütunlu biçimi.",
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND " + q.re("sql_query", `(?i)(`+unionConstPattern+`|UNION\s+(ALL\s+)?SELECT\s+(@@version|user\s*\(\)|version\s*\(\)|database\s*\(\))|LOAD_FILE\s*\(|OPENROWSET)`)
		}},
	{Key: "sqli_command", Label: "SQL Injection - Command Execution", Basis: "pattern", Severity: "high",
		Desc: "SQL üzerinden işletim sistemi komutu çalıştırma ve dosyaya yazma",
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND " + q.re("sql_query", `(?i)(EXEC(UTE)?\s+(master\.\.?|sys\.)?(xp_cmdshell|sp_OACreate)\b|\bxp_cmdshell\s+['"@N(]|INTO\s+(OUT|DUMP)FILE|LOAD\s+DATA\s+(LOCAL\s+)?INFILE|dbms_java\.run|/bin/(sh|bash)|;\s*(rm|wget|curl)\s)`)
		}},
	{Key: "sqli_side_channel", Label: "SQL Injection - Side Channel", Basis: "pattern", Severity: "medium",
		Desc: "SLEEP / BENCHMARK / WAITFOR DELAY / pg_sleep ile zamanlama tabanlı keşif",
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND " + q.re("sql_query", `(?i)(\bSLEEP\s*\(\s*\d|\bBENCHMARK\s*\(\s*\d|WAITFOR\s+DELAY\s+'|pg_sleep\s*\()`)
		}},
	{Key: "dos", Label: "Database Denial of Service", Basis: "behavior", Severity: "medium",
		Desc: "Bir kullanıcının saatlik SQL hacmi kendi olağan (medyan) hacminin 10 katı ve 10.000 üzeri olan saatler",
		Note: "Kullanıcının kendi geçmişiyle kıyaslanır (en az 6 aktif saat); tüm sistemin birlikte yükselmesi veya sürekli yoğun servis hesapları işaretlenmez.",
		pred: func(q *secQB, win string) string {
			grouped := fmt.Sprintf(`SELECT db_user, toStartOfHour(sql_timestamp) h, sum(event_count) c FROM global_db_activity_logs WHERE %s AND %s AND db_user != '' AND NOT match(db_user, '%s') GROUP BY db_user, h`,
				win, secSQLScope, strings.ReplaceAll(secSystemRE, `\`, `\\`))
			return fmt.Sprintf(`%s AND (db_user, toStartOfHour(sql_timestamp)) IN (
				SELECT db_user, h FROM (SELECT db_user, h, c, median(c) OVER (PARTITION BY db_user) m, count() OVER (PARTITION BY db_user) n FROM (%s))
				WHERE c >= 10000 AND n >= 6 AND c >= 10 * m)`, secSQLScope, grouped)
		}},
	{Key: "data_leak", Label: "Insider Threat - Possible Data Leak", Basis: "behavior", Severity: "high",
		Desc: "Kullanıcının saatlik SELECT hacmi kendi olağan hacminin 10 katı ve 5.000 üzeri olan saatler",
		Note: "En az 6 aktif saati olan kullanıcılar için kendi geçmişiyle kıyaslanır; sürekli yüksek hacimli servis hesapları işaretlenmez.",
		pred: func(q *secQB, win string) string {
			grouped := fmt.Sprintf(`SELECT db_user, toStartOfHour(sql_timestamp) h, sum(event_count) c FROM global_db_activity_logs WHERE %s AND %s AND %s = 'SELECT' AND db_user != '' AND NOT match(db_user, '%s') GROUP BY db_user, h`,
				win, secSQLScope, commandClassExpr(), strings.ReplaceAll(secSystemRE, `\`, `\\`))
			return fmt.Sprintf(`%s AND %s = 'SELECT' AND (db_user, toStartOfHour(sql_timestamp)) IN (
				SELECT db_user, h FROM (SELECT db_user, h, c, avg(c) OVER (PARTITION BY db_user) a, count() OVER (PARTITION BY db_user) n FROM (%s))
				WHERE c >= 5000 AND n >= 6 AND c >= 10 * a)`, secSQLScope, commandClassExpr(), grouped)
		}},
	{Key: "data_tampering", Label: "Data Tampering", Basis: "pattern", Severity: "high",
		Desc: "WHERE koşulsuz UPDATE / DELETE ve TRUNCATE TABLE (kitlesel veri değiştirme/silme; geçici # tabloları ve @ tablo değişkenleri hariç)",
		Note: "Koşullu UPDATE/DELETE olağan veri akışıdır, sayılmaz.",
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND ((" + q.re("sql_query", `(?i)^\s*(DELETE\s+(FROM\s+)?\S+|UPDATE\s+\S+\s+SET\s)`) + " AND NOT " + q.re("sql_query", `(?i)\bWHERE\b`) +
				" AND NOT " + q.re("sql_query", `(?i)^\s*(DELETE\s+(FROM\s+)?|UPDATE\s+)[\[\"]?[#@]`) + ") OR " +
				q.re("sql_query", `(?i)^\s*TRUNCATE\s+TABLE\b`) + ")"
		}},
	{Key: "schema_tampering", Label: "Schema Tampering", Basis: "pattern", Severity: "high",
		Desc: "Kalıcı nesne silme: DROP TABLE/DATABASE/SCHEMA/VIEW/PROCEDURE/USER/LOGIN (geçici # tabloları hariç)",
		Note: "CREATE/ALTER olağan değişiklik yönetimidir; kalıcı DROP işlemleri sayılır.",
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND ((" + q.re("sql_query", `(?i)^\s*DROP\s+(TABLE|DATABASE|SCHEMA|VIEW|PROCEDURE|FUNCTION|TRIGGER|USER|LOGIN|ROLE)\b`) +
				" AND NOT " + q.re("sql_query", `(?i)^\s*DROP\s+TABLE\s+(IF\s+EXISTS\s+)?[\[\"]?[#@]`) + ") OR verb IN ('dropDatabase','dropCollection','dropUser'))"
		}},
	{Key: "malicious_proc", Label: "Malicious Stored Procedure", Basis: "pattern", Severity: "high",
		Desc: "Saklı yordam gövdesinde OS komutu, yetki yükseltme veya veritabanı/login silme",
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND " + q.re("sql_query", `(?is)CREATE\s+(OR\s+REPLACE\s+)?PROC(EDURE)?\b.{0,1000}(xp_cmdshell|sp_OACreate|sp_addsrvrolemember|DROP\s+(DATABASE|LOGIN|USER))`)
		}},
	{Key: "priv_esc", Label: "Privilege Escalation", Basis: "pattern", Severity: "medium",
		Desc: "GRANT, CREATE/ALTER USER/LOGIN/ROLE ve sunucu rolüne üye ekleme (inceleme gerektirir)",
		Note: "Yönetici hesapların planlı yetki işlemleri de burada görünür; gerekliyse değişiklik talebiyle karşılaştırın.",
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND (" + q.re("sql_query", `(?i)^\s*(GRANT|CREATE\s+(USER|LOGIN|ROLE)|ALTER\s+(USER|LOGIN|ROLE|SERVER\s+ROLE)|EXEC(UTE)?\s+sp_add(srv)?rolemember)\b`) + " OR verb IN ('createUser','grantRolesToUser'))"
		}},
	{Key: "xss", Label: "Cross-Site Scripting Attack", Basis: "pattern", Severity: "low",
		Desc: "SQL'deki değerlere gömülü XSS yükü (betik etiketi, olay işleyicisi, javascript:/data: şeması, atlatma biçimleri); karar libinjection'ındır",
		// The decision is analytics_xss.go: the candidate pattern + the libinjection decision (qs_xss_verdicts). The "<Script.sql>" editor tab in DBeaver's session name
		// is not counted as XSS (the 2.0.74 lab false alarm). When the definition changes the old hits are rebuilt once (secPatternsBackfill).
		pred: func(q *secQB, win string) string {
			return secSQLScope + " AND " + xssPred(q)
		}},
}

func secDetectorByKey(key string) *secDetector {
	for i := range securityDetectors {
		if securityDetectors[i].Key == key {
			return &securityDetectors[i]
		}
	}
	return nil
}

// secPrefilter: a cheap pre-filter for the SQL pattern detections.
func secPrefilter() string {
	hints := append(append([]string{}, secHints...), xssHints...)
	quoted := make([]string, len(hints))
	for i, h := range hints {
		quoted[i] = "'" + strings.ReplaceAll(h, "'", `\'`) + "'"
	}
	return "multiSearchAnyCaseInsensitive(sql_query, [" + strings.Join(quoted, ",") + "]) OR verb IN ('dropDatabase','dropCollection','dropUser','createUser','grantRolesToUser')"
}

// secHotPairsSQL: behaviour anomaly per user-hour (dos / data_leak). The baseline is computed from the user's
// WHOLE history (from the summary table); only the hours in the selected range are marked.
// The returned query gives (db_user, hour, c, m): c = hourly executions, m = the user's median hourly volume.
func secHotPairsSQL(kind string, rg dashRange, includeSystem bool) (string, []any) {
	threshold, extra := 10000, ""
	if kind == "data_leak" {
		threshold, extra = 5000, " AND cls = 'SELECT'"
	}
	var args []any
	sys := ""
	if !includeSystem {
		sys = " AND NOT match(db_user, ?)"
		args = append(args, secSystemRE)
	}
	q := fmt.Sprintf(`SELECT db_user, hour, c, m FROM (
		SELECT db_user, hour, c, median(c) OVER (PARTITION BY db_user) AS m, count() OVER (PARTITION BY db_user) AS n
		FROM (SELECT db_user, hour, sum(execs) AS c FROM dash_facts_hourly WHERE %s%s AND db_user != ''%s GROUP BY db_user, hour))
		WHERE %s AND c >= %d AND n >= 6 AND c >= 10 * m`, dashSQLTypes, extra, sys, rg.tw("hour"), threshold)
	return q, args
}

// secHitsWhere: the condition on dash_sec_hits. System accounts are excluded only in pattern/behaviour detections.
func secHitsWhere(rg dashRange, detector string, includeSystem bool, user, ip, rule string) (string, []any) {
	where := rg.tw("ts") + " AND detector = ?"
	args := []any{detector}
	if detector != "failed_login" && detector != "alert" && !includeSystem {
		where += " AND NOT match(db_user, ?)"
		args = append(args, secSystemRE)
	}
	if user != "" {
		if user == "(bilinmeyen)" {
			where += " AND db_user IN ('', '?')"
		} else {
			where += " AND db_user = ?"
			args = append(args, user)
		}
	}
	if ip != "" {
		where += " AND client_ip = ?"
		args = append(args, ip)
	}
	if rule != "" {
		where += " AND rule = ?"
		args = append(args, rule)
	}
	return where, args
}

// secBurstKey: the key of the brute-force burst (user, client IP, 10-minute bucket). If the user is unknown (empty or Guardium's "?"
// placeholder) the attempts are evaluated together by IP only.
func secBurstKey(tsCol string) string {
	return "(" + loginUserKey("db_user") + ", client_ip, toStartOfInterval(" + tsCol + ", INTERVAL 10 MINUTE))"
}

// secBurstSet: at least secBurstSize failed logins in 10 minutes from the same client IP (and known user); the rows are in the secBurstKey form.
func secBurstSet(rg dashRange, includeSystem bool) (string, []any) {
	where, args := secHitsWhere(rg, "failed_login", true, "", "", "")
	if !includeSystem {
		where += " AND NOT match(db_user, ?)"
		args = append(args, secSystemRE)
	}
	return fmt.Sprintf(`SELECT %s AS u, client_ip, toStartOfInterval(ts, INTERVAL 10 MINUTE) AS b FROM dash_sec_hits WHERE %s GROUP BY u, client_ip, b HAVING count() >= %d`,
		loginUserKey("db_user"), where, secBurstSize), args
}

type secEventRow struct {
	Time      string `json:"time"`
	Type      string `json:"request_type"`
	User      string `json:"user"`
	IP        string `json:"ip"`
	DB        string `json:"db"`
	Verb      string `json:"verb"`
	Objects   string `json:"objects"`
	SQL       string `json:"sql"`
	Error     string `json:"error"`
	Rule      string `json:"rule"`
	Policy    string `json:"policy"`
	Severity  string `json:"severity"`
	Session   string `json:"session_id"`
	Succeeded string `json:"succeeded"`
	Source    string `json:"source"`
	File      string `json:"source_file"`
	// Server: the database server (entity id: address, else name); Program: the client program that ran it; OSUser: the client's operating system user.
	Server  string `json:"server"`
	Program string `json:"program"`
	OSUser  string `json:"os_user"`
	// QueryHash: normalizedQueryHash(sql_query) (the digest of the SQL with values turned into ?); the false-positive marking targets this pattern.
	QueryHash string `json:"query_hash,omitempty"`
}

// secFetchEvents: fetches the full detail of the id list from the raw read (pruned by the time limit). The hit table (dash_sec_hits) also keeps the events
// that dropped from the hot tier: if the events are older than the hot partition, the locked archive files of only the days of the hits are also read (not the whole range).
// 2.0.67 lab: 13 events were counted in ROOT's "Brute Force Attack" category, and because the events were in 2024 it showed "No sample record".
// times: the times of the hits (the day set is from these).
func (gm *GuardiumManager) secFetchEvents(ctx context.Context, ids []uuid.UUID, times []time.Time, minTS, maxTS time.Time, sqlLen int) map[uuid.UUID]secEventRow {
	out := map[uuid.UUID]secEventRow{}
	if len(ids) == 0 {
		return out
	}
	src := "global_db_activity_logs"
	if gm.ColdSource != nil {
		days := map[string]bool{}
		for _, t := range times {
			days[t.UTC().Format("20060102")] = true
		}
		pctx := context.WithValue(ctx, coldDaysKey{}, &coldPrune{coldDays: days, hotCond: dayRangesCond(days), hotDays: days})
		if sub, ok := gm.ColdSource(pctx, minTS.UTC(), maxTS.UTC().Add(time.Second)); ok {
			src = "(" + sub + ") AS global_db_activity_logs"
		}
	}
	rows, err := gm.Repo.Conn.Query(ctx, fmt.Sprintf(`SELECT log_id, formatDateTime(sql_timestamp, '%%F %%T'), request_type, db_user, client_ip, db_name, verb, objects,
		substring(sql_query, 1, %d), error, rule_description, policy_name, severity, session_id, succeeded, source, source_file, `+assetExpr+`, if(toString(source_program) != '', toString(source_program), toString(program)), os_user,
		toString(normalizedQueryHash(sql_query))
		FROM %s WHERE sql_timestamp >= ? AND sql_timestamp <= ? AND log_id IN (?) ORDER BY sql_timestamp DESC LIMIT 1 BY log_id`, sqlLen, src), minTS, chSecondCeil(maxTS), ids)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var e secEventRow
		if rows.Scan(&id, &e.Time, &e.Type, &e.User, &e.IP, &e.DB, &e.Verb, &e.Objects, &e.SQL, &e.Error, &e.Rule, &e.Policy, &e.Severity, &e.Session, &e.Succeeded, &e.Source, &e.File, &e.Server, &e.Program, &e.OSUser, &e.QueryHash) == nil {
			out[id] = e
		}
	}
	return out
}

// SecurityEventsHandler: GET /api/v1/analytics/dash/events?key=&hours=|from=&to=&user=&ip=&rule=&include_system=&limit=&offset=[&group=1|&gk=]
// Returns the events behind a number on the dashboard (including full SQL) paged.
func (gm *GuardiumManager) SecurityEventsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	qp := r.URL.Query()
	rg := parseDashRange(r)
	includeSystem := qp.Get("include_system") == "1"
	key := qp.Get("key")
	user, ip, rule := strings.TrimSpace(qp.Get("user")), strings.TrimSpace(qp.Get("ip")), strings.TrimSpace(qp.Get("rule"))
	limit, _ := strconv.Atoi(qp.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset, _ := strconv.Atoi(qp.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Guardium eşleme tabloları hazırlanamadı: ", "Guardium mapping tables could not be prepared: ", err))
		return
	}
	// Grouped view: events that are the same except for time in a single row (analytics_security_group.go).
	if grouped, gk := secGroupedRequested(r); grouped {
		gm.secEventsGrouped(w, ctx, key, rg, includeSystem, user, ip, rule, gk, limit, offset)
		return
	}
	conn := gm.Repo.Conn

	isPattern := false
	if d := secDetectorByKey(key); d != nil && d.Basis == "pattern" {
		isPattern = true
	}
	var total uint64
	events := []secEventRow{}

	switch {
	case isPattern || key == "failed_logins" || key == "alert" || key == "brute_force":
		det := key
		if key == "failed_logins" || key == "brute_force" {
			det = "failed_login"
		}
		where, args := secHitsWhere(rg, det, includeSystem, user, ip, rule)
		if key == "brute_force" {
			burst, bargs := secBurstSet(rg, includeSystem)
			where += " AND " + secBurstKey("ts") + " IN (" + burst + ")"
			args = append(args, bargs...)
		}
		if err := conn.QueryRow(ctx, "SELECT count() FROM dash_sec_hits WHERE "+where, args...).Scan(&total); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olay sayısı alınamadı: ", "event count could not be retrieved: ", err))
			return
		}
		// So that hits with equal times (Guardium time is mostly at second resolution) do not shift between pages: log_id is the second sort key.
		rows, err := conn.Query(ctx, fmt.Sprintf("SELECT ts, log_id FROM dash_sec_hits WHERE %s ORDER BY ts DESC, log_id DESC LIMIT %d OFFSET %d", where, limit, offset), args...)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar alınamadı: ", "events could not be retrieved: ", err))
			return
		}
		var ids []uuid.UUID
		var times []time.Time
		var minTS, maxTS time.Time
		for rows.Next() {
			var ts time.Time
			var id uuid.UUID
			if err := rows.Scan(&ts, &id); err != nil {
				rows.Close()
				writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar okunamadı: ", "events could not be read: ", err))
				return
			}
			ids, times = append(ids, id), append(times, ts)
			if minTS.IsZero() || ts.Before(minTS) {
				minTS = ts
			}
			if ts.After(maxTS) {
				maxTS = ts
			}
		}
		rerr := rows.Err()
		rows.Close()
		if rerr != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar okunamadı: ", "events could not be read: ", rerr))
			return
		}
		det2 := gm.secFetchEvents(ctx, ids, times, minTS, maxTS, 20000)
		for _, id := range ids {
			if e, ok := det2[id]; ok {
				events = append(events, e)
			}
		}
	case key == "dos" || key == "data_leak":
		hot, hargs := secHotPairsSQL(key, rg, includeSystem)
		where := rg.tw("sql_timestamp") + " AND " + dashSQLTypes + " AND (db_user, toStartOfHour(sql_timestamp)) IN (SELECT db_user, hour FROM (" + hot + "))"
		args := append([]any{}, hargs...)
		if key == "data_leak" {
			where += " AND " + commandClassExpr() + " = 'SELECT'"
		}
		if user != "" {
			where += " AND db_user = ?"
			args = append(args, user)
		}
		if err := conn.QueryRow(ctx, "SELECT uniqExact(log_id) FROM global_db_activity_logs WHERE "+where, args...).Scan(&total); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olay sayısı alınamadı: ", "event count could not be retrieved: ", err))
			return
		}
		rows, err := conn.Query(ctx, `SELECT log_id, formatDateTime(sql_timestamp, '%F %T'), request_type, db_user, client_ip, db_name, verb, objects,
			substring(sql_query, 1, 20000), error, rule_description, policy_name, severity, session_id, succeeded, source, source_file, `+assetExpr+`, if(toString(source_program) != '', toString(source_program), toString(program)), os_user
			FROM global_db_activity_logs WHERE `+where+fmt.Sprintf(` ORDER BY sql_timestamp DESC, log_id DESC LIMIT 1 BY log_id LIMIT %d OFFSET %d`, limit, offset), args...)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar alınamadı: ", "events could not be retrieved: ", err))
			return
		}
		for rows.Next() {
			var id uuid.UUID
			var e secEventRow
			if err := rows.Scan(&id, &e.Time, &e.Type, &e.User, &e.IP, &e.DB, &e.Verb, &e.Objects, &e.SQL, &e.Error, &e.Rule, &e.Policy, &e.Severity, &e.Session, &e.Succeeded, &e.Source, &e.File, &e.Server, &e.Program, &e.OSUser); err != nil {
				rows.Close()
				writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar okunamadı: ", "events could not be read: ", err))
				return
			}
			events = append(events, e)
		}
		rerr := rows.Err()
		rows.Close()
		if rerr != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar okunamadı: ", "events could not be read: ", rerr))
			return
		}
	default:
		writeJSONErrorLoc(w, http.StatusBadRequest, L("bilinmeyen anahtar: "+key, "unknown key: "+key))
		return
	}
	json.NewEncoder(w).Encode(map[string]interface{}{"total": total, "limit": limit, "offset": offset, "events": events})
}

type secActor struct {
	User         string         `json:"user"`
	RiskyEvents  int            `json:"risky_events"`
	FailedLogins int            `json:"failed_logins"`
	Categories   map[string]int `json:"categories"`
	LastSeen     string         `json:"last_seen"`
}

func (gm *GuardiumManager) buildSecurityDash(ctx context.Context, rg dashRange, includeSystem bool) (map[string]interface{}, error) {
	conn := gm.Repo.Conn
	type catAgg struct {
		count   int
		samples []map[string]string
	}
	cats := map[string]*catAgg{}
	for _, d := range securityDetectors {
		cats[d.Key] = &catAgg{samples: []map[string]string{}}
	}
	actors := map[string]*secActor{}
	var mu sync.Mutex // actors/cats writes (the sections run concurrently)
	var par dashPar
	getActor := func(u string) *secActor {
		if u == "" || u == "?" {
			u = "(bilinmeyen)"
		}
		a := actors[u]
		if a == nil {
			a = &secActor{User: u, Categories: map[string]int{}}
			actors[u] = a
		}
		return a
	}
	bump := func(a *secActor, last time.Time) {
		if s := last.Format("2006-01-02 15:04:05"); s > a.LastSeen {
			a.LastSeen = s
		}
	}

	// 1) Pattern detections: category x user counts (from the hit table).
	var patErr error
	par.do(func() {
		var patternKeys []string
		for _, d := range securityDetectors {
			if d.Basis == "pattern" {
				patternKeys = append(patternKeys, "'"+d.Key+"'")
			}
		}
		where := rg.tw("ts") + " AND detector IN (" + strings.Join(patternKeys, ",") + ")"
		var args []any
		if !includeSystem {
			where += " AND NOT match(db_user, ?)"
			args = append(args, secSystemRE)
		}
		if rows, err := conn.Query(ctx, `SELECT detector, db_user, count(), max(ts) FROM dash_sec_hits WHERE `+where+` GROUP BY detector, db_user`, args...); err == nil {
			for rows.Next() {
				var det, u string
				var c uint64
				var last time.Time
				if err := rows.Scan(&det, &u, &c, &last); err != nil {
					par.note("desen tespitleri", err)
					continue
				}
				if cats[det] == nil {
					continue
				}
				mu.Lock()
				cats[det].count += int(c)
				a := getActor(u)
				a.RiskyEvents += int(c)
				a.Categories[det] += int(c)
				bump(a, last)
				mu.Unlock()
			}
			par.note("desen tespitleri", rows.Err())
			rows.Close()
		} else {
			patErr = err
			return
		}
		// Samples: the newest 25 hits per category; the detail from the raw table.
		type hitRef struct {
			det string
			ts  time.Time
			id  uuid.UUID
		}
		var refs []hitRef
		var ids []uuid.UUID
		var times []time.Time
		var minTS, maxTS time.Time
		if rows, err := conn.Query(ctx, `SELECT detector, ts, log_id FROM dash_sec_hits WHERE `+where+` ORDER BY ts DESC LIMIT 25 BY detector`, args...); err == nil {
			for rows.Next() {
				var h hitRef
				if err := rows.Scan(&h.det, &h.ts, &h.id); err != nil {
					par.note("tespit örnekleri", err)
					continue
				}
				refs = append(refs, h)
				ids, times = append(ids, h.id), append(times, h.ts)
				if minTS.IsZero() || h.ts.Before(minTS) {
					minTS = h.ts
				}
				if h.ts.After(maxTS) {
					maxTS = h.ts
				}
			}
			par.note("tespit örnekleri", rows.Err())
			rows.Close()
		} else {
			par.note("tespit örnekleri", err)
		}
		detail := gm.secFetchEvents(ctx, ids, times, minTS, maxTS, 500)
		mu.Lock()
		for _, h := range refs {
			if e, ok := detail[h.id]; ok && cats[h.det] != nil {
				cats[h.det].samples = append(cats[h.det].samples, map[string]string{"time": e.Time, "user": e.User, "ip": e.IP, "verb": e.Verb, "sql": e.SQL, "source": e.Source})
			}
		}
		mu.Unlock()
	})

	// 2) Failed logins (definition: login_failed.go): all attempts per user + 10-minute bursts (brute force).
	// The empty and "?" user are collected in the "(unknown)" actor (getActor).
	var failedLoginEvents uint64
	par.do(func() {
		fw, fargs := secHitsWhere(rg, "failed_login", true, "", "", "")
		if rows, err := conn.Query(ctx, `SELECT db_user, count(), max(ts) FROM dash_sec_hits WHERE `+fw+` GROUP BY db_user`, fargs...); err == nil {
			for rows.Next() {
				var u string
				var c uint64
				var last time.Time
				if err := rows.Scan(&u, &c, &last); err != nil {
					par.note("başarısız girişler", err)
					continue
				}
				mu.Lock()
				failedLoginEvents += c
				a := getActor(u)
				a.FailedLogins += int(c)
				bump(a, last)
				mu.Unlock()
			}
			par.note("başarısız girişler", rows.Err())
			rows.Close()
		} else {
			par.note("başarısız girişler", err)
		}
	})
	par.do(func() {
		bw, bargs := secHitsWhere(rg, "failed_login", true, "", "", "")
		if !includeSystem {
			bw += " AND NOT match(db_user, ?)"
			bargs = append(bargs, secSystemRE)
		}
		burstSQL := fmt.Sprintf(`SELECT %s AS u, client_ip, toStartOfInterval(ts, INTERVAL 10 MINUTE) AS b, count() AS c, max(ts) AS last FROM dash_sec_hits WHERE %s
		GROUP BY u, client_ip, b HAVING c >= %d ORDER BY last DESC`, loginUserKey("db_user"), bw, secBurstSize)
		if rows, err := conn.Query(ctx, burstSQL, bargs...); err == nil {
			for rows.Next() {
				var u, ip string
				var b, last time.Time
				var c uint64
				if err := rows.Scan(&u, &ip, &b, &c, &last); err != nil {
					par.note("kaba kuvvet denemeleri", err)
					continue
				}
				mu.Lock()
				cats["brute_force"].count += int(c)
				a := getActor(u)
				a.RiskyEvents += int(c)
				a.Categories["brute_force"] += int(c)
				bump(a, last)
				mu.Unlock()
				if len(cats["brute_force"].samples) < 25 {
					cats["brute_force"].samples = append(cats["brute_force"].samples, map[string]string{
						"time": last.Format("2006-01-02 15:04:05"), "user": a.User, "ip": ip, "verb": "LOGIN",
						"sql": fmt.Sprintf("%d başarısız giriş / 10 dk (%s)", c, b.Format("15:04")), "source": "",
					})
				}
			}
			par.note("kaba kuvvet denemeleri", rows.Err())
			rows.Close()
		} else {
			par.note("kaba kuvvet denemeleri", err)
		}
	})

	// 3) Behaviour detections (hourly volume relative to the user's own history).
	for _, kind := range []string{"dos", "data_leak"} {
		kind := kind
		par.do(func() {
			hot, hargs := secHotPairsSQL(kind, rg, includeSystem)
			rows, err := conn.Query(ctx, hot+" ORDER BY c DESC", hargs...)
			if err != nil {
				par.note(kind, err)
				return
			}
			for rows.Next() {
				var u string
				var h time.Time
				var c uint64
				var m float64
				if err := rows.Scan(&u, &h, &c, &m); err != nil {
					par.note(kind, err)
					continue
				}
				mu.Lock()
				ca := cats[kind]
				ca.count++ // number of hour windows (not events)
				a := getActor(u)
				a.RiskyEvents++
				a.Categories[kind]++
				bump(a, h)
				if len(ca.samples) < 25 {
					ca.samples = append(ca.samples, map[string]string{
						"time": h.Format("2006-01-02 15:04:05"), "user": u, "ip": "", "verb": "VOLUME",
						"sql": fmt.Sprintf("%s: bu saatte %s yürütme (kullanıcının olağan saatlik medyanı ≈ %s)", u, fmtThousands(int64(c)), fmtThousands(int64(m))), "source": "",
					})
				}
				mu.Unlock()
			}
			par.note(kind, rows.Err())
			rows.Close()
		})
	}

	// 4) Guardium policy alarms (severity > 0) and records for logging purposes only.
	type alertRule struct {
		Rule     string `json:"rule"`
		Policy   string `json:"policy"`
		Severity string `json:"severity"`
		Count    uint64 `json:"count"`
		Users    uint64 `json:"users"`
		Last     string `json:"last_seen"`
	}
	alerts := []alertRule{}
	var alertTotal, infoViolations uint64
	par.do(func() {
		if ar, err := conn.Query(ctx, `SELECT rule, policy, severity, sum(events), uniqExact(db_user), formatDateTime(max(hour), '%F %T') FROM dash_facts_hourly
		WHERE `+rg.fw()+` AND request_type = 'POLICY_VIOLATION' AND severity NOT IN ('', '0') GROUP BY rule, policy, severity ORDER BY 4 DESC LIMIT 25`); err == nil {
			for ar.Next() {
				var a alertRule
				if err := ar.Scan(&a.Rule, &a.Policy, &a.Severity, &a.Count, &a.Users, &a.Last); err != nil {
					par.note("Guardium alarmları", err)
					continue
				}
				alerts = append(alerts, a)
				alertTotal += a.Count
			}
			par.note("Guardium alarmları", ar.Err())
			ar.Close()
		} else {
			par.note("Guardium alarmları", err)
		}
		par.note("bilgi kayıtları", conn.QueryRow(ctx, `SELECT coalesce(sum(events), 0) FROM dash_facts_hourly WHERE `+rg.fw()+` AND request_type = 'POLICY_VIOLATION' AND severity IN ('', '0')`).Scan(&infoViolations))
	})

	// 5) Summary and hourly volume.
	var sqlEvents, failedSQL, systemEvents uint64
	par.do(func() {
		par.note("özet", conn.QueryRow(ctx, `SELECT coalesce(sum(execs), 0), coalesce(sumIf(events + folded, succeeded IN `+dashFailedSet+`), 0), coalesce(sumIf(execs, match(db_user, ?)), 0)
		FROM dash_facts_hourly WHERE `+rg.fw()+` AND `+dashSQLTypes, secSystemRE).Scan(&sqlEvents, &failedSQL, &systemEvents))
	})
	type hourVol struct {
		H string `json:"h"`
		C uint64 `json:"c"`
	}
	hourly := []hourVol{}
	par.do(func() {
		if hr, err := conn.Query(ctx, `SELECT formatDateTime(hour, '%Y-%m-%d %H:00') AS h, sum(execs) FROM dash_facts_hourly WHERE `+rg.fw()+` AND `+dashSQLTypes+` GROUP BY hour ORDER BY hour`); err == nil {
			for hr.Next() {
				var v hourVol
				if err := hr.Scan(&v.H, &v.C); err != nil {
					par.note("saatlik hacim", err)
					continue
				}
				hourly = append(hourly, v)
			}
			par.note("saatlik hacim", hr.Err())
			hr.Close()
		} else {
			par.note("saatlik hacim", err)
		}
	})
	par.wg.Wait()
	if patErr != nil {
		return nil, patErr
	}

	catOut := make([]map[string]interface{}, 0, len(securityDetectors))
	riskyTotal := 0
	for _, d := range securityDetectors {
		ca := cats[d.Key]
		riskyTotal += ca.count
		catOut = append(catOut, map[string]interface{}{
			"key": d.Key, "label": d.Label, "desc": d.Desc, "basis": d.Basis, "severity": d.Severity, "note": d.Note,
			"count": ca.count, "samples": ca.samples, "unit": unitOf(d.Basis, d.Key),
		})
	}
	actorList := make([]*secActor, 0, len(actors))
	for _, a := range actors {
		if a.RiskyEvents > 0 || a.FailedLogins > 0 {
			actorList = append(actorList, a)
		}
	}
	sort.Slice(actorList, func(i, j int) bool {
		if actorList[i].RiskyEvents != actorList[j].RiskyEvents {
			return actorList[i].RiskyEvents > actorList[j].RiskyEvents
		}
		return actorList[i].FailedLogins > actorList[j].FailedLogins
	})
	if len(actorList) > 50 {
		actorList = actorList[:50]
	}
	return par.mark(map[string]interface{}{
		"include_system":         includeSystem,
		"total_events":           sqlEvents,
		"failed_events":          failedSQL,
		"failed_logins":          failedLoginEvents,
		"risky_events":           riskyTotal,
		"actor_count":            len(actorList),
		"categories":             catOut,
		"threat_actors":          actorList,
		"hourly_volume":          hourly,
		"guardium_alerts":        alerts,
		"guardium_alert_total":   alertTotal,
		"guardium_info_records":  infoViolations,
		"system_events_excluded": map[string]interface{}{"count": systemEvents, "applied": !includeSystem},
	}), nil
}

// unitOf: of the behaviour detections, dos/data_leak count hour windows that show an anomaly, not events.
func unitOf(basis, key string) string {
	if key == "dos" || key == "data_leak" {
		return "hour"
	}
	return "event"
}

// fmtThousands writes n with "." as the thousands separator (Turkish notation); the sign stays in front.
func fmtThousands(n int64) string { return groupDigits(strconv.FormatInt(n, 10), '.') }

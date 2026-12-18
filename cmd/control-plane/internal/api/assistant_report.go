// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Q&A's list is one of the ready reports: the answer sentence (how many events, first/last, most) comes from the summary or a scan; all the events
// are the parameterised run of the compliance report selected from the plan by rule (Reports > server pagination, full count,
// CSV/PDF, scheduled delivery). The report selection is not left to the model: operation type / failed / violation are clear from the plan, and a 4B model
// choosing among 30 report names would be less reliable. The report engine does not re-apply the template's saved filters on the server
// (guardium_reports.go), so the parameters are sent together with the template's filters.

// AskReport is the openable report of the answer.
type AskReport struct {
	Name string `json:"name"`
	// NameEN: the English display name of the ready report (Name is the Turkish id, it is the one sent to open it in Reports; 2.0.107).
	NameEN string                    `json:"name_en,omitempty"`
	Params []GuardiumReportParamItem `json:"params"`
	From   time.Time                 `json:"from"`
	To     time.Time                 `json:"to"`
	// Dropped: filters that could not be carried to the report (the report does not apply them; the list can be wider than in the answer).
	Dropped []string `json:"dropped,omitempty"`
	// GroupBy: in a "most ..." answer the report opens in count mode (report_aggregate.go): the dimension and counts in the answer. A summary report (User
	// Activity Summary) is already grouped, it is empty there.
	GroupBy string `json:"group_by,omitempty"`
	// Columns: the columns of the selected ready report (display names; 2.0.119, shown in the "Create with AI" steps). In count mode (GroupBy)
	// the report shows dimension + event count; the column list is still the base report's.
	Columns []string `json:"columns,omitempty"`
}

// The names of the compliance templates (report_default_audit.go). TestAskReportNamesExist checks that the names are in the catalogue.
const (
	askRepAllSQL     = "SQL Aktivitesi (Tümü)"
	askRepSelect     = "Veri Okuma (SELECT)"
	askRepDML        = "Veri Değişikliği (DML: INSERT / UPDATE / DELETE)"
	askRepDDL        = "Şema Değişiklikleri (DDL: CREATE / ALTER / DROP)"
	askRepDCL        = "Yetki Değişiklikleri (DCL: GRANT / REVOKE)"
	askRepExec       = "Saklı Yordam ve Komut Çalıştırma (EXEC / CALL)"
	askRepFailed     = "Başarısız SQL Komutları"
	askRepViolations = "Politika İhlalleri (Alarmlar)"
	askRepUserSum    = "Kullanıcı Aktivite Özeti"
	// askRepAllSessions: the login sequence (successful login following a failed login) report: all sessions and login attempts.
	askRepAllSessions = "Tüm Oturumlar (Kaynak ve Süre)"
	// askRepLoginFailed: failed login attempts (fix120-c): the report carries the login_attempt=failed definition itself.
	askRepLoginFailed = "Başarısız Oturum Açma Denemeleri"
)

// askConceptParams: concept filter key -> report parameter (assistant_concepts_load.go askConceptReportCond turns these into the same condition).
var askConceptParams = []struct{ filter, param string }{
	{"offhours", "qs_off_hours"}, {"sensitive", "qs_sensitive"}, {"rows", "qs_rows"}, {"accounts", "qs_accounts"}, {"dormant", "qs_dormant"}, {"sequence", "qs_login_seq"},
}

// askVerbClass: operation verb -> the report engine's operation class (command_class.go) and that class's report.
var askVerbClass = map[string]string{
	"SELECT": "SELECT", "WITH": "SELECT", "SHOW": "SELECT",
	"INSERT": "DML", "UPDATE": "DML", "DELETE": "DML", "MERGE": "DML", "UPSERT": "DML",
	"CREATE": "DDL", "ALTER": "DDL", "DROP": "DDL", "TRUNCATE": "DDL", "RENAME": "DDL",
	"GRANT": "DCL", "REVOKE": "DCL", "DENY": "DCL",
	"EXEC": "EXEC", "EXECUTE": "EXEC", "CALL": "EXEC",
}

var askClassReport = map[string]string{"SELECT": askRepSelect, "DML": askRepDML, "DDL": askRepDDL, "DCL": askRepDCL, "EXEC": askRepExec}

// askClassVerbs: all the verbs of the class (the verb filter is added only when part of the class is asked).
func askClassVerbs(class string) map[string]bool {
	out := map[string]bool{}
	for v, c := range askVerbClass {
		if c == class {
			out[v] = true
		}
	}
	return out
}

var askEngineRE = map[string]string{
	"ORACLE": `(?i)oracle`, "SQLSERVER": `(?i)(mssql|sql ?server)`, "POSTGRESQL": `(?i)postgres`, "MYSQL": `(?i)(mysql|maria)`,
	"MONGODB": `(?i)mongo`, "COUCHBASE": `(?i)couchbase`, "DB2": `(?i)db2`, "HANA": `(?i)hana`,
}

func reAlt(vals []string) string {
	q := make([]string, len(vals))
	for i, v := range vals {
		q[i] = regexp.QuoteMeta(v)
	}
	return strings.Join(q, "|")
}

// eqOrAny: a single value is exact equality ("=name"), with several a case-insensitive exact-match regular expression.
func eqOrAny(vals []string) string {
	if len(vals) == 1 && !strings.ContainsAny(vals[0], "%") {
		return "=" + vals[0]
	}
	return "~(?i)^(" + reAlt(vals) + ")$"
}

func splitVals(v string) []string {
	var out []string
	for _, x := range strings.Split(v, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// askReportFor: the plan's report (excluding removed filters) and parameters. from/to: the report's time range.
func askReportFor(plan askPlan, ignore map[string]bool, groupBy string, from, to time.Time) *AskReport {
	byKey := map[string]askFilter{}
	var sqlPh, objText []string
	for _, f := range plan.Filters {
		if ignore[f.Key] {
			continue
		}
		switch {
		case strings.HasPrefix(f.Key, "sql"):
			sqlPh = append(sqlPh, f.Value)
		case strings.HasPrefix(f.Key, "objtext"):
			objText = append(objText, f.Value)
		default:
			byKey[f.Key] = f
		}
	}
	// Params is never nil: in a template without filters (User Activity Summary) null would go in the JSON and the UI would crash (2.0.37 lab).
	rep := &AskReport{From: from.UTC(), To: to.UTC(), Params: []GuardiumReportParamItem{}}
	extra := []GuardiumReportParamItem{}
	set := func(k, v string) { extra = append(extra, GuardiumReportParamItem{Key: k, Value: v}) }

	// Report: violation > failed > single operation class > "most users" summary > all SQL.
	var classes []string
	var verbs []string
	if f, ok := byKey["op"]; ok {
		seen := map[string]bool{}
		for _, v := range splitVals(f.Value) {
			v = strings.ToUpper(v)
			verbs = append(verbs, v)
			if c := askVerbClass[v]; c != "" && !seen[c] {
				seen[c] = true
				classes = append(classes, c)
			}
		}
		sort.Strings(classes)
	}
	// If no operation type was given but the SQL command is known ("DROP TABLE") the report is selected from the command's class.
	if len(classes) == 0 {
		seen := map[string]bool{}
		for _, p := range sqlPh {
			if w := strings.Fields(strings.ToUpper(p)); len(w) > 0 {
				if c := askVerbClass[w[0]]; c != "" && !seen[c] {
					seen[c] = true
					classes = append(classes, c)
				}
			}
		}
		sort.Strings(classes)
	}
	_, failed := byKey["status"]
	_, violation := byKey["violation"]
	_, sequence := byKey["sequence"]
	_, loginFailed := byKey["loginfailed"]
	switch {
	case sequence:
		rep.Name = askRepAllSessions
	case loginFailed:
		rep.Name = askRepLoginFailed
	case violation:
		rep.Name = askRepViolations
	case failed:
		rep.Name = askRepFailed
	case len(classes) == 1:
		rep.Name = askClassReport[classes[0]]
	default:
		rep.Name = askRepAllSQL
	}
	// "Most users" also opens in count mode (until 2.0.52 the User Activity Summary opened: the numbers in the answer were not in the report).
	if _, ok := aggDims[groupBy]; ok {
		rep.GroupBy = groupBy
	}
	if len(classes) > 1 || (len(classes) == 1 && (failed || violation) && !sequence && !loginFailed) {
		set("command_class", "~^("+strings.Join(classes, "|")+")$")
	}
	// If the SQL statement starts with a command verb ("DROP TABLE") the verb must start with that verb (the same as the filter in the answer; CREATE PROCEDURE is not counted).
	if len(verbs) == 0 {
		for _, p := range sqlPh {
			if w := strings.Fields(strings.ToUpper(p)); len(w) > 0 && askVerbClass[w[0]] != "" {
				verbs = append(verbs, w[0])
			}
		}
		if len(verbs) > 0 && len(classes) == 1 {
			set("verb", `~(?i)^(`+reAlt(uniqStrings(verbs))+`)\b`)
			verbs = nil
		}
	}
	// If only part of the class was asked (DROP, GRANT...) the verb filter: verbs such as "DROP TABLE" match by the first word.
	if len(verbs) > 0 && len(classes) == 1 {
		all := askClassVerbs(classes[0])
		partial := false
		for v := range all {
			if !containsStr(verbs, v) {
				partial = true
			}
		}
		if partial {
			set("verb", `~(?i)^(`+reAlt(uniqStrings(verbs))+`)\b`)
		}
	}
	if f, ok := byKey["user"]; ok {
		set("db_user", eqOrAny(splitVals(f.Value)))
	}
	if f, ok := byKey["database"]; ok {
		set("db_name", eqOrAny(splitVals(f.Value)))
	}
	hostParam := func(ipKey, hostKey, v string) {
		var ips, hosts []string
		for _, x := range splitVals(v) {
			if net.ParseIP(x) != nil {
				ips = append(ips, x)
			} else {
				hosts = append(hosts, x)
			}
		}
		if len(ips) > 0 {
			set(ipKey, eqOrAny(ips))
		}
		if len(hosts) > 0 {
			set(hostKey, eqOrAny(hosts))
		}
	}
	if f, ok := byKey["server"]; ok {
		hostParam("server_ip", "server_hostname", f.Value)
	}
	if f, ok := byKey["client"]; ok {
		hostParam("client_ip", "client_hostname", f.Value)
	}
	if f, ok := byKey["engine"]; ok {
		var res []string
		for _, e := range splitVals(f.Value) {
			if r := askEngineRE[e]; r != "" {
				res = append(res, strings.TrimPrefix(r, "(?i)"))
			}
		}
		if len(res) > 0 {
			set("server_type", "~(?i)("+strings.Join(res, "|")+")")
		}
	}
	// Concept filters (2.0.119): the value is the filter's Value ("=" prefix: exact match).
	for _, cp := range askConceptParams {
		if f, ok := byKey[cp.filter]; ok {
			set(cp.param, "="+f.Value)
		}
	}
	// SQL text: the report parameter is per key; several statements are searched in order as "A ... B".
	if len(sqlPh) > 0 {
		parts := make([]string, len(sqlPh))
		for i, p := range sqlPh {
			w := strings.Fields(p)
			for k := range w {
				w[k] = regexp.QuoteMeta(w[k])
			}
			parts[i] = strings.Join(w, `\s+`)
			if isWordByte(p[0]) {
				parts[i] = `\b` + parts[i]
			}
			if isWordByte(p[len(p)-1]) {
				parts[i] += `\b`
			}
		}
		set("sql_query", "~(?i)"+strings.Join(parts, ".*"))
		if len(sqlPh) > 1 {
			rep.Dropped = append(rep.Dropped, "sql-order")
		}
	}
	// Object: a name in the dictionary in the object column, a name that is in the SQL text (in two spellings) in the SQL, or in the object if SQL is already used.
	if f, ok := byKey["object"]; ok {
		set("objects", "~(?i)(^|,)\\s*("+reAlt(splitVals(f.Value))+")\\s*(,|$)")
	}
	if len(objText) > 0 {
		var forms []string
		for _, o := range objText {
			forms = append(forms, o)
			if a := askFold(o); a != strings.ToLower(o) {
				forms = append(forms, a)
			}
		}
		key := "sql_query"
		if len(sqlPh) > 0 {
			key = "objects"
		}
		set(key, "~(?i)("+reAlt(forms)+")")
	}

	// The template's own filters first; if the same key comes from the plan, the one in the plan applies.
	for _, t := range defaultAuditReportTemplates() {
		if t.Name != rep.Name {
			continue
		}
		for _, sp := range t.SavedParams {
			overridden := false
			for _, e := range extra {
				if e.Key == sp.Key {
					overridden = true
				}
			}
			if !overridden {
				rep.Params = append(rep.Params, sp)
			}
		}
	}
	rep.Params = append(rep.Params, extra...)
	rep.NameEN = builtinReportNameEN(rep.Name)
	rep.Columns = askReportColumns(rep.Name)
	return rep
}

// askReportColumns: the display names of the ready report's columns (nil if none).
func askReportColumns(name string) []string {
	for _, t := range defaultAuditReportTemplates() {
		if t.Name != name {
			continue
		}
		out := make([]string, 0, len(t.Columns))
		for _, c := range t.Columns {
			lbl := qubesightColumnLabels[c]
			if lbl == "" {
				lbl = c
			}
			out = append(out, lbl)
		}
		return out
	}
	return nil
}

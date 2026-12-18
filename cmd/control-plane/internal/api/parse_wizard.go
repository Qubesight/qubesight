// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/cmdclass"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/worker"
)

// Pipeline -> Parsing rules: visibility of the built-in parsers and rule preview (New rule wizard, Unrecognised logs actions).
//
// Parsing is done in Vector (parse_raw, vector.yaml.tmpl); the preview is the Go counterpart of the same steps (only the path of the user's rule: built-in LEEF
// priority, the parse_regex named groups, the json_payload / kv_payload body, field mapping, assignment from the canonical key to the column, extra_fields). It is NOT
// a separate engine: the rule is still written to system_policies and compiled into the Vector configuration by the same path; the preview only shows what will be stored BEFORE saving.
// The column priority and the extra_fields exclusion list are read from the template (previewColumns below and the template must change together; TestPreviewColumnsFollowTemplate).

// builtinParser: a read-only "Built-in" row in the rule list.
type builtinParser struct {
	ID       string `json:"id"`
	Layer    string `json:"layer"`               // vector | worker
	Rows24h  uint64 `json:"rows_24h"`            // events this parser wrote in the last 24 hours
	LastSeen string `json:"last_seen,omitempty"` // son olay (received_at, UTC)
}

type userRuleStat struct {
	Name     string `json:"name"`
	Rows24h  uint64 `json:"rows_24h"`
	LastSeen string `json:"last_seen,omitempty"`
}

// builtinParserIDs: the order and layer of the built-in parsers (the name/description on the screen are in the UI dictionary: sysPol.builtin.<id>).
var builtinParserIDs = []struct{ ID, Layer string }{
	{"guardium_leef", "vector"},
	{"guardium_json", "vector"},
	{"guardium_restore", "worker"},
	{"filebeat", "worker"},
	{"eventhub", "worker"},
	{"kinesis", "worker"},
	{"cloudwatch", "worker"},
	{"postgres_self", "worker"},
	{"sap_hana", "worker"},
	{"mysql_self", "worker"},
	{"mssql_self", "worker"},
	{"oracle_self", "worker"},
	{"clickhouse_self", "worker"},
	// A new self-managed engine: add (id, "worker") here, the matching builtinStatsQuery branch (vendor/product as the parser writes them) and the
	// two dictionary maps (names, covers) in pipeWiz.en.ts / pipeWiz.tr.ts.
}

// builtinStatsQuery: counts the events of the last 24 hours by the parser that wrote them. The product of rows recognised by a user parsing rule is the rule name
// (parse_raw: parsed.product = rule name); "legacy_unrecognized" are unrecognised rows written to the event table before the fix (the product is Guardium, not LEEF/JSON).
const builtinStatsQuery = `
	SELECT multiIf(
		source LIKE 'restore:%', 'guardium_restore',
		vendor = 'SAP' AND product = 'SAP HANA', 'sap_hana',
		vendor = 'PostgreSQL' AND startsWith(product, 'PostgreSQL'), 'postgres_self',
		vendor IN ('MariaDB', 'Percona') OR (vendor = 'MySQL' AND startsWith(product, 'MySQL Enterprise Audit')), 'mysql_self',
		vendor = 'Microsoft' AND product = 'SQL Server', 'mssql_self',
		vendor = 'Oracle' AND product = 'Oracle Database', 'oracle_self',
		vendor = 'ClickHouse', 'clickhouse_self',
		source LIKE 'filebeat%' OR log_source LIKE 'filebeat%', 'filebeat',
		source LIKE 'eventhub:%', 'eventhub',
		source LIKE 'kinesis:%', 'kinesis',
		source LIKE 'cloudwatch:%' OR ` + db.CWLHistorySourceSQL + `, 'cloudwatch',
		product = 'Guardium' AND position(raw_payload, 'LEEF:') > 0, 'guardium_leef',
		product = 'Guardium' AND position(raw_payload, '{') > 0, 'guardium_json',
		product = 'Guardium', 'legacy_unrecognized',
		concat('rule:', product)) AS k,
		count() AS n, toString(max(received_at)) AS last
	FROM global_db_activity_logs
	WHERE received_at > now() - INTERVAL 1 DAY
	GROUP BY k`

// BuiltinParsersHandler: GET /api/v1/system/parsers/builtin - the built-in parsers, the matches of user rules in the last 24 hours, the quarantine
// queue and the default action of the ingest policy (SAVE if no rule matches).
func (pm *PolicyManager) BuiltinParsersHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET gerekli", "GET required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	counts := map[string]builtinParser{}
	rules := []userRuleStat{}
	var legacy uint64
	statsErr := ""
	if pm.Repo == nil || pm.Repo.Conn == nil {
		statsErr = "clickhouse"
	} else if rows, err := pm.Repo.Conn.Query(ctx, builtinStatsQuery); err != nil {
		statsErr = err.Error()
	} else {
		for rows.Next() {
			var k, last string
			var n uint64
			if rows.Scan(&k, &n, &last) != nil {
				continue
			}
			switch {
			case strings.HasPrefix(k, "rule:"):
				rules = append(rules, userRuleStat{Name: strings.TrimPrefix(k, "rule:"), Rows24h: n, LastSeen: last})
			case k == "legacy_unrecognized":
				legacy = n
			default:
				counts[k] = builtinParser{ID: k, Rows24h: n, LastSeen: last}
			}
		}
		rows.Close()
	}
	out := make([]builtinParser, 0, len(builtinParserIDs))
	for _, b := range builtinParserIDs {
		c := counts[b.ID]
		c.ID, c.Layer = b.ID, b.Layer
		out = append(out, c)
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].Rows24h > rules[j].Rows24h })
	var queueRows uint64
	queueLast := ""
	if pm.Repo != nil && pm.Repo.Conn != nil {
		_ = pm.Repo.Conn.QueryRow(ctx, `SELECT toUInt64(uniqExact(log_id)), if(count() = 0, '', toString(max(event_time))) FROM unparsed_logs_queue`).Scan(&queueRows, &queueLast)
	}
	resp := map[string]any{
		"window_hours":          24,
		"parsers":               out,
		"user_rules":            rules,
		"legacy_unrecognized":   legacy,
		"unparsed_queue":        map[string]any{"rows": queueRows, "last_seen": queueLast},
		"default_ingest_action": "LOG",
		"targets":               parseTargets,
	}
	if statsErr != "" {
		resp["stats_error"] = statsErr
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// parseTargets: the wizard's mapping targets (canonical key -> event table column). The key is the value of the field mapping; parse_raw reduces it to the canonical
// form (lowercase, no underscores) and writes it to the column.
var parseTargets = []map[string]string{
	{"key": "time", "column": "sql_timestamp"},
	{"key": "db_user", "column": "db_user"},
	{"key": "os_user", "column": "os_user"},
	{"key": "app_user_name", "column": "app_user_name"},
	{"key": "client_ip", "column": "client_ip"},
	{"key": "client_port", "column": "client_port"},
	{"key": "client_hostname", "column": "client_hostname"},
	{"key": "server_ip", "column": "server_ip"},
	{"key": "server_port", "column": "server_port"},
	{"key": "server_hostname", "column": "server_hostname"},
	{"key": "server_type", "column": "server_type"},
	{"key": "service_name", "column": "service_name"},
	{"key": "db_name", "column": "db_name"},
	{"key": "source_program", "column": "source_program"},
	{"key": "session_id", "column": "session_id"},
	{"key": "sql", "column": "sql_query"},
	{"key": "verb", "column": "verb"},
	{"key": "objects", "column": "objects"},
	{"key": "severity", "column": "severity"},
	{"key": "error", "column": "error"},
}

// previewColumns: the subset of the column assignments in parse_raw (vector.yaml.tmpl) shown in the preview; for each column the canonical keys read
// and the default value, in the order of the template.
var previewColumns = []struct {
	Column string
	Keys   []string
	Def    string
}{
	{"client_ip", []string{"src", "clientip"}, "127.0.0.1"},
	{"client_port", []string{"srcport", "clientport"}, ""},
	{"client_hostname", []string{"clienthostname"}, ""},
	{"server_ip", []string{"dst", "serverip", "destip", "destinationip"}, ""},
	{"server_port", []string{"dstport", "serverport", "destport", "destinationport"}, ""},
	{"server_hostname", []string{"serverhostname"}, ""},
	{"server_type", []string{"servertype"}, ""},
	{"service_name", []string{"servicename"}, ""},
	{"db_user", []string{"dbuser"}, "unknown"},
	{"os_user", []string{"osuser"}, ""},
	{"app_user_name", []string{"usrname", "appusername"}, ""},
	{"source_program", []string{"sourceprogram"}, ""},
	{"db_name", []string{"dbname"}, ""},
	{"session_id", []string{"sessionid"}, ""},
	{"sql_query", []string{"sql", "sqlquery", "sqlstring"}, ""},
	{"verb", []string{"verb"}, ""},
	{"objects", []string{"objects", "object"}, ""},
	{"request_type", []string{"type", "requesttype"}, "DB_SQL"},
	{"severity", []string{"severity"}, ""},
	{"error", []string{"error", "lasterror"}, ""},
}

// extraExcludeRe: the canonical keys that parse_raw does NOT write to extra_fields; read from the list in the template (so the two places do not diverge).
var extraExcludeRe = func() *regexp.Regexp {
	m := regexp.MustCompile(`extra = filter\(n\) -> \|k, _v\| \{ !match\(k, r'(\^\(\?:[a-z|]+\)\$)'\)`).FindStringSubmatch(vectorConfigTpl)
	if m == nil {
		return regexp.MustCompile(`^$`)
	}
	return regexp.MustCompile(m[1])
}()

var leefHeaderRe = regexp.MustCompile(`LEEF:(?P<leef_version>[^|]*)\|(?P<vendor>[^|]*)\|(?P<product>[^|]*)\|(?P<leef_severity>[^|]*)\|(?P<event_name>[^|]*)\|(?P<extension>.*)`)

// canonKey: the key reduction in parse_raw (lowercase, no underscores).
func canonKey(k string) string { return strings.ToLower(strings.ReplaceAll(k, "_", "")) }

// vrlParseKeyValue is the preview counterpart of VRL parse_key_value (Vector 0.38, default whitespace=lenient, accept_standalone_key=true): it splits on the field separator
// outside quotes, splits at the first key/value separator, strips the quotes of a double-quoted key/value, a key without a value becomes true, a duplicate key
// becomes an array (it is an array in VRL too and cannot be written to a text column).
func vrlParseKeyValue(text, kvDelim, fieldDelim string) (map[string]any, []string) {
	out := map[string]any{}
	order := []string{}
	if kvDelim == "" {
		kvDelim = "="
	}
	if fieldDelim == "" {
		fieldDelim = " "
	}
	var fields []string
	var cur strings.Builder
	inQ := false
	for i := 0; i < len(text); {
		if text[i] == '"' {
			inQ = !inQ
			cur.WriteByte('"')
			i++
			continue
		}
		if !inQ && strings.HasPrefix(text[i:], fieldDelim) {
			fields = append(fields, cur.String())
			cur.Reset()
			i += len(fieldDelim)
			continue
		}
		cur.WriteByte(text[i])
		i++
	}
	fields = append(fields, cur.String())
	unq := func(s string) string {
		s = strings.TrimSpace(s)
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			return s[1 : len(s)-1]
		}
		return s
	}
	for _, f := range fields {
		if strings.TrimSpace(f) == "" {
			continue
		}
		var k string
		var v any
		if i := indexOutsideQuotes(f, kvDelim); i >= 0 {
			k, v = unq(f[:i]), unq(f[i+len(kvDelim):])
		} else {
			k, v = unq(f), true
		}
		if k == "" {
			continue
		}
		if prev, ok := out[k]; ok {
			if arr, isArr := prev.([]any); isArr {
				out[k] = append(arr, v)
			} else {
				out[k] = []any{prev, v}
			}
			continue
		}
		out[k] = v
		order = append(order, k)
	}
	return out, order
}

func indexOutsideQuotes(s, sep string) int {
	inQ := false
	for i := 0; i < len(s); i++ {
		if s[i] == '"' {
			inQ = !inQ
			continue
		}
		if !inQ && strings.HasPrefix(s[i:], sep) {
			return i
		}
	}
	return -1
}

// vrlStr: the counterpart of VRL string(x) ?? "" (only text values are text; numbers, bools and arrays fall to empty text).
func vrlStr(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

type previewField struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Canon: the canonical key; Column: the column this key is written to (if empty to extra_fields or nowhere).
	Canon  string `json:"canon"`
	Column string `json:"column,omitempty"`
	Extra  bool   `json:"extra,omitempty"`
	Mapped string `json:"mapped_to,omitempty"`
}

type samplePreview struct {
	Raw          string            `json:"raw"`
	Matched      bool              `json:"matched"`
	BuiltinFirst string            `json:"builtin_first,omitempty"` // a built-in parser reads this row before the rule (the rule is not applied)
	ShadowedBy   string            `json:"shadowed_by,omitempty"`   // another parsing rule that comes first matches
	Fields       []previewField    `json:"fields,omitempty"`
	Columns      map[string]string `json:"columns,omitempty"`
	Extra        map[string]string `json:"extra_fields,omitempty"`
	QueryType    string            `json:"query_type,omitempty"`
	TimeSource   string            `json:"time_source,omitempty"` // mapped | now
	TimeError    string            `json:"time_error,omitempty"`  // the worker cannot read this format -> the row falls into quarantine
	Warnings     []string          `json:"warnings,omitempty"`
	Source       string            `json:"source,omitempty"`
	EventTime    string            `json:"event_time,omitempty"`
}

// previewParserRule shows how a PARSER_RULE is applied to a single row, in the order of parse_raw.
func previewParserRule(p db.SystemPolicy, re *regexp.Regexp, sample string) samplePreview {
	out := samplePreview{Raw: sample}
	// parse_raw tries the built-in LEEF first: if the first marker in the text is LEEF and the header is complete the user rule does not run at all.
	if li := strings.Index(sample, "LEEF:"); li >= 0 {
		if ji := strings.Index(sample, "{"); ji < 0 || li < ji {
			if leefHeaderRe.MatchString(sample) {
				out.BuiltinFirst = "guardium_leef"
			}
		}
	}
	m := re.FindStringSubmatchIndex(sample)
	if m == nil {
		return out
	}
	out.Matched = true
	parsed := map[string]any{}
	order := []string{}
	for i, name := range re.SubexpNames() {
		if name == "" || m[2*i] < 0 {
			continue
		}
		parsed[name] = sample[m[2*i]:m[2*i+1]]
		order = append(order, name)
	}
	mappings, _, _ := sanitizeFieldMappings(p.FieldMappings)
	kv := parserKVOptions(p.RegexPattern, mappings)
	mappedTo := map[string]string{}
	mappedSrc := map[string]bool{}
	applyMappings := func(src map[string]any) {
		for logF, sysF := range kv.Mappings {
			if v, ok := src[logF]; ok {
				s, _ := vrlStr(v)
				parsed[sysF] = s
				mappedTo[logF] = sysF
				mappedSrc[canonKey(logF)] = true
				if !containsStr(order, sysF) {
					order = append(order, sysF)
				}
			}
		}
	}
	if jp, ok := parsed["json_payload"].(string); ok {
		var jd map[string]any
		if json.Unmarshal([]byte(jp), &jd) != nil {
			out.Warnings = append(out.Warnings, "json_invalid")
			jd = map[string]any{}
		}
		keys := make([]string, 0, len(jd))
		for k := range jd {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, seen := parsed[k]; !seen {
				order = append(order, k)
			}
			parsed[k] = jd[k]
		}
		applyMappings(jd)
	}
	if kp, ok := parsed["kv_payload"].(string); ok && kv.Enabled {
		kvd, korder := vrlParseKeyValue(kp, kv.Value, kv.Field)
		delete(parsed, "kv_payload")
		order = removeStr(order, "kv_payload")
		for _, k := range korder {
			if _, seen := parsed[k]; !seen {
				order = append(order, k)
			}
			parsed[k] = kvd[k]
			if _, isArr := kvd[k].([]any); isArr {
				out.Warnings = append(out.Warnings, "duplicate_key:"+k)
			}
		}
		applyMappings(kvd)
	}
	// Canonical keys: among keys that reduce to the same canonical name the one that comes LATER in the order wins (VRL map_keys behaviour).
	n := map[string]any{}
	for _, k := range order {
		if v, ok := parsed[k]; ok {
			n[canonKey(k)] = v
		}
	}
	str := func(keys ...string) (string, bool) {
		for _, k := range keys {
			if v, ok := n[k]; ok {
				if s, ok := vrlStr(v); ok {
					return s, true
				}
			}
		}
		return "", false
	}
	cols := map[string]string{}
	colOf := map[string]string{}
	for _, c := range previewColumns {
		v, ok := str(c.Keys...)
		if !ok {
			v = c.Def
		}
		cols[c.Column] = v
		for _, k := range c.Keys {
			if _, exists := colOf[k]; !exists {
				colOf[k] = c.Column
			}
		}
	}
	for _, k := range []string{"devtime", "time", "receipttime", "sqltimestamp"} {
		colOf[k] = "sql_timestamp"
	}
	// Event time: devTime -> time -> receiptTime -> sql_timestamp -> ingest time (the qs* keys come only from the SNMP listener; ignored in a user rule).
	if ts, ok := str("devtime", "time", "receipttime", "sqltimestamp"); ok {
		out.TimeSource = "mapped"
		cols["sql_timestamp"] = ts
		if _, err := worker.ParseEventTimeString(ts); err != nil {
			out.TimeError = ts
		}
	} else {
		out.TimeSource = "now"
		cols["sql_timestamp"] = ""
	}
	// log_source: the rule's name if there is no server type (parse_raw: parsed.product = rule name).
	if cols["server_type"] != "" {
		cols["log_source"] = cols["server_type"]
	} else {
		cols["log_source"] = p.Name
	}
	cols["product"] = p.Name
	if pr, ok := parsed["product"].(string); ok && pr != "" {
		cols["product"] = pr
	}
	out.QueryType = queryTypeHint(cols["verb"], cols["sql_query"])
	extra := map[string]string{}
	for _, k := range order {
		ck := canonKey(k)
		v := parsed[k]
		s, isStr := vrlStr(v)
		if !isStr {
			if v == nil {
				continue
			}
			b, _ := json.Marshal(v)
			s = string(b)
		}
		f := previewField{Key: k, Value: s, Canon: ck, Column: colOf[ck], Mapped: mappedTo[k]}
		if f.Column == "" && !extraExcludeRe.MatchString(ck) && !mappedSrc[ck] {
			f.Extra = true
			extra[ck] = s
		}
		out.Fields = append(out.Fields, f)
	}
	out.Columns = cols
	if len(extra) > 0 {
		out.Extra = extra
	}
	return out
}

// queryTypeHint: preview of the row's query type (query_category); the same as the worker's "write directly" path: the verb (the first in a multi-verb list), otherwise
// the start of the SQL is classified from the shared classification table (internal/cmdclass; the same as the command class at read time). UNKNOWN if not recognised.
func queryTypeHint(verb, sql string) string {
	if c := cmdclass.WorkerCategory(cmdclass.OpClass(verb)); c != "" {
		return c
	}
	if c := cmdclass.WorkerCategory(cmdclass.SQLOpClass(sql)); c != "" {
		return c
	}
	return "UNKNOWN"
}

func removeStr(list []string, s string) []string {
	out := list[:0:0]
	for _, x := range list {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

// routingCondition produces the Vector condition of an ignore/classification rule (the same as renderVectorConfigIngest).
func routingCondition(p db.SystemPolicy) string {
	if strings.HasPrefix(p.RegexPattern, "EXACT:") {
		return fmt.Sprintf(`string!(.raw_payload) == "%s"`, vrlText(strings.TrimPrefix(p.RegexPattern, "EXACT:")))
	}
	return fmt.Sprintf(`match(string!(.raw_payload), r'%s')`, vrlRegex(p.RegexPattern))
}

// policyMatches: whether an ignore/classification rule matches the row (the Go counterpart of the condition in Vector).
func policyMatches(p db.SystemPolicy, re *regexp.Regexp, line string) bool {
	if strings.HasPrefix(p.RegexPattern, "EXACT:") {
		return line == strings.TrimPrefix(p.RegexPattern, "EXACT:")
	}
	return re != nil && re.MatchString(line)
}

const previewQueueScan = 500

// PolicyPreviewHandler: POST /api/v1/system/policies/preview {policy, samples[]} - shows what the rule would do WITHOUT SAVING it:
//   - PARSER_RULE: for each sample and the last 500 rows of the quarantine queue the match, the split keys/values, the values to be written to columns, extra_fields,
//     a time format warning, the built-in parser or other rule that reads first.
//   - IGNORE / SYSTEM_ALERT / SYSTEM_INFO / SYSTEM_EVENT: the Vector condition, the match of the samples, the number of rows that would be deleted from the queue on save and (if EXACT)
//     the number of UNKNOWN rows that would be deleted from the event table.
func (pm *PolicyManager) PolicyPreviewHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req struct {
		Policy  db.SystemPolicy `json:"policy"`
		Samples []string        `json:"samples"`
		Queue   *bool           `json:"queue"`
	}
	if r.Body == nil || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req) != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
		return
	}
	p := req.Policy
	p.PolicyType = strings.ToUpper(strings.TrimSpace(p.PolicyType))
	if p.Name == "" {
		p.Name = "preview"
	}
	if len(req.Samples) > 20 {
		req.Samples = req.Samples[:20]
	}
	resp := map[string]any{"policy_type": p.PolicyType}
	if err := validateSystemPolicy(p); err != nil {
		resp["valid"] = false
		resp["error"] = err.Error()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}
	resp["valid"] = true
	var re *regexp.Regexp
	if !strings.HasPrefix(p.RegexPattern, "EXACT:") && strings.TrimSpace(p.RegexPattern) != "" {
		re, _ = regexp.Compile(p.RegexPattern) // validateSystemPolicy derledi
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	wantQueue := req.Queue == nil || *req.Queue

	if p.PolicyType == "PARSER_RULE" {
		if re == nil {
			resp["valid"] = false
			resp["error"] = "ayrıştırma kuralı bir düzenli ifade olmalı (EXACT: kullanılamaz)"
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		// Existing parsing rules are tried in Vector in list order (newest first); a new rule goes to the very front, an edited rule stays in place.
		var earlier []db.SystemPolicy
		if all, err := pm.listSystemPolicies(ctx); err == nil {
			for _, x := range all {
				if x.PolicyType != "PARSER_RULE" || strings.HasPrefix(x.RegexPattern, "EXACT:") {
					continue
				}
				if p.ID != "" && x.ID == p.ID {
					break
				}
				if p.ID != "" {
					earlier = append(earlier, x)
				}
			}
		}
		shadow := func(line string) string {
			for _, x := range earlier {
				if xr, err := regexp.Compile(x.RegexPattern); err == nil && xr.MatchString(line) {
					return x.Name
				}
			}
			return ""
		}
		samples := make([]samplePreview, 0, len(req.Samples))
		for _, s := range req.Samples {
			sp := previewParserRule(p, re, s)
			sp.ShadowedBy = shadow(s)
			samples = append(samples, sp)
		}
		resp["samples"] = samples
		if wantQueue && pm.Repo != nil && pm.Repo.Conn != nil {
			rows, err := pm.Repo.Conn.Query(ctx, `SELECT raw_payload, source, toString(event_time) FROM unparsed_logs_queue ORDER BY event_time DESC LIMIT ?`, previewQueueScan)
			if err == nil {
				scanned, matched := 0, 0
				examples := []samplePreview{}
				for rows.Next() {
					var raw, src, at string
					if rows.Scan(&raw, &src, &at) != nil {
						continue
					}
					scanned++
					if !re.MatchString(raw) {
						continue
					}
					matched++
					if len(examples) < 10 {
						sp := previewParserRule(p, re, raw)
						sp.Source, sp.EventTime = src, at
						sp.ShadowedBy = shadow(raw)
						examples = append(examples, sp)
					}
				}
				rows.Close()
				resp["queue"] = map[string]any{"scanned": scanned, "matched": matched, "examples": examples}
			} else {
				resp["queue_error"] = err.Error()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	// Ignore / classification / legitimate: the condition and its effect.
	if regexPolicyTypes[p.PolicyType] {
		resp["vector_condition"] = routingCondition(p)
	}
	effect := map[string]string{"IGNORE": "drop", "SYSTEM_ALERT": "tag_alert", "SYSTEM_INFO": "tag_info", "SYSTEM_EVENT": "queue_only", "DB_ALERT": "worker_alert"}[p.PolicyType]
	resp["effect"] = effect
	matches := make([]bool, 0, len(req.Samples))
	for _, s := range req.Samples {
		matches = append(matches, policyMatches(p, re, s))
	}
	resp["sample_matches"] = matches
	if wantQueue && pm.Repo != nil && pm.Repo.Conn != nil && p.PolicyType != "DB_ALERT" && p.PolicyType != "DB_RULE" {
		var nQueue, nActivity uint64
		if strings.HasPrefix(p.RegexPattern, "EXACT:") {
			exact := strings.TrimPrefix(p.RegexPattern, "EXACT:")
			_ = pm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM unparsed_logs_queue WHERE raw_payload = ?`, exact).Scan(&nQueue)
			_ = pm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM global_db_activity_logs WHERE raw_payload = ? AND query_category = 'UNKNOWN'`, exact).Scan(&nActivity)
			resp["retro"] = map[string]any{"queue_delete": nQueue, "activity_unknown_delete": nActivity}
		} else if p.PolicyType == "IGNORE" {
			re2 := namedGroupRe.ReplaceAllString(p.RegexPattern, "(")
			_ = pm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM unparsed_logs_queue WHERE match(raw_payload, ?)`, re2).Scan(&nQueue)
			resp["retro"] = map[string]any{"queue_delete": nQueue, "activity_unknown_delete": 0}
		} else {
			re2 := namedGroupRe.ReplaceAllString(p.RegexPattern, "(")
			_ = pm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM unparsed_logs_queue WHERE match(raw_payload, ?)`, re2).Scan(&nQueue)
			resp["queue_matches"] = nQueue
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

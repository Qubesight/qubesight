// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/sqlmask"
)

// The data policy for what goes to the model (2.0.98, user decision: "smart masking should be the default"). The same three modes for both the in-app AI providers and the MCP
// keys:
//   - open (Open): values go as they are (for an in-house / local model).
//   - smart (Smart masking, DEFAULT): every value type in the SQL is replaced with a token that names it ('<TCKN>', '<EMAIL>', <NUM>...); attack
//     traces and equality/tautology stay recognisable (sqlmask.Smart). A "<field>_signals" is written next to the masked statement.
//   - strict (Strict): the SQL text never goes; only the operation type, objects, length and traces.
//
// Storage (no migration): at the provider llm_providers.options.data_policy (the JSONB in 070); if absent it is derived from the old mask_literals - true (default)
// -> smart, false -> open (in 067 the column default is TRUE: false only if the administrator explicitly turned it off). On an MCP key, "data:open" or "data:strict" in api_keys.scopes;
// if neither is present, smart (old keys included).

type dataPolicy string

const (
	dataOpen   dataPolicy = "open"
	dataSmart  dataPolicy = "smart"
	dataStrict dataPolicy = "strict"
)

// parseDataPolicy: an empty or unknown value is not accepted (ok=false).
func parseDataPolicy(s string) (dataPolicy, bool) {
	switch dataPolicy(strings.TrimSpace(strings.ToLower(s))) {
	case dataOpen:
		return dataOpen, true
	case dataSmart:
		return dataSmart, true
	case dataStrict:
		return dataStrict, true
	}
	return "", false
}

// dataPolicy: the provider's effective policy.
func (p llmProvider) dataPolicy() dataPolicy {
	if pol, ok := parseDataPolicy(p.Options.DataPolicy); ok {
		return pol
	}
	if p.MaskLiterals {
		return dataSmart
	}
	return dataOpen
}

// mcpKeyScopePrefix: the scope prefix of the key's data policy (data:open | data:strict; no scope is written for smart).
const mcpKeyScopePrefix = "data:"

func dataPolicyFromScopes(scopes []string) dataPolicy {
	for _, s := range scopes {
		if strings.HasPrefix(s, mcpKeyScopePrefix) {
			if pol, ok := parseDataPolicy(strings.TrimPrefix(s, mcpKeyScopePrefix)); ok {
				return pol
			}
		}
	}
	return dataSmart
}

// mcpDataPolicy: the call's (the API key's) policy; in a non-key session (browser) the default is also smart.
func mcpDataPolicy(r *http.Request) dataPolicy {
	if sess, ok := auth.SessionFromContext(r.Context()); ok && sess != nil {
		return dataPolicyFromScopes(sess.Scopes)
	}
	return dataSmart
}

// ---- sensitive column classes in the catalogue (the smart token's class= field) ----

var modelColumnClasses = struct {
	mu   sync.Mutex
	at   time.Time
	m    map[string]string
	load func(context.Context) map[string]string
}{}

// setModelColumnClasses connects the class source (when Assurance is set up).
func (a *Assurance) setModelColumnClasses() {
	modelColumnClasses.mu.Lock()
	defer modelColumnClasses.mu.Unlock()
	modelColumnClasses.load = func(ctx context.Context) map[string]string {
		out := map[string]string{}
		if a == nil || a.GM == nil {
			return out
		}
		db := a.pg()
		if db == nil {
			return out
		}
		// Column name (lower case, without table prefix) -> class. Since which table a value belongs to cannot be safely derived from the SQL, only the names that appear in the catalogue
		// with a SINGLE class are used (e.g. "tckn" is Identity in every table); names that have different classes in different tables or generic names ("id",
		// "no", "code" ...) are not labelled - better to write no class than a misleading one.
		rows, err := db.QueryContext(ctx, `SELECT lower(column_name), label FROM (`+sensitiveFindingsUnion+`) u
			WHERE column_name <> '' AND label <> '' GROUP BY 1, 2 LIMIT 50000`)
		if err != nil {
			return out
		}
		defer rows.Close()
		ambiguous := map[string]bool{}
		for rows.Next() {
			var col, label string
			if rows.Scan(&col, &label) != nil || modelClassStop[col] {
				continue
			}
			if old, seen := out[col]; seen && old != label {
				ambiguous[col] = true
				continue
			}
			out[col] = label
		}
		for col := range ambiguous {
			delete(out, col)
		}
		return out
	}
}

// modelClassStop: generic column names whose class has no meaning independent of the table.
var modelClassStop = map[string]bool{"id": true, "no": true, "key": true, "code": true, "value": true, "type": true, "status": true, "name": true, "date": true}

// columnClassFn: cached (5 min) column -> class; nil if there is no source.
func columnClassFn(ctx context.Context) sqlmask.ColumnClass {
	modelColumnClasses.mu.Lock()
	defer modelColumnClasses.mu.Unlock()
	if modelColumnClasses.load == nil {
		return nil
	}
	if modelColumnClasses.m == nil || time.Since(modelColumnClasses.at) > 5*time.Minute {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		modelColumnClasses.m = modelColumnClasses.load(c)
		cancel()
		modelColumnClasses.at = time.Now()
	}
	m := modelColumnClasses.m
	if len(m) == 0 {
		return nil
	}
	return func(col string) string { return m[col] }
}

// ---- uygulama ----

// modelMaskStats: the number of statements masked in a result (for the "masking" summary in the response).
type modelMaskStats struct {
	Statements int
	Signals    map[string]bool
}

// maskForModel masks the SQL texts in a tool result according to the policy. Keys that look like SQL (chatSQLKey) and all texts starting with a SQL command
// (chatSQLStart) are counted as SQL; other texts stay as they are.
func maskForModel(ctx context.Context, v any, pol dataPolicy) (any, modelMaskStats) {
	st := modelMaskStats{Signals: map[string]bool{}}
	if pol == dataOpen {
		return v, st
	}
	cls := columnClassFn(ctx)
	return maskWalk(v, "", pol, cls, sqlmask.DialectUnknown, &st), st
}

// modelErrorKey: fields that carry database error text (SEC-05 #13: "Duplicate entry 'ali@x.com'..." carries a value).
var modelErrorKey = regexp.MustCompile(`(?i)^(error|errors|error_message|error_text|err|exception|sql_error|db_error|last_error)$`)

// rowDialect: the dialect of the server type in the row if there is one, otherwise the one from the top level.
func rowDialect(m map[string]any, inherited sqlmask.Dialect) sqlmask.Dialect {
	for _, k := range []string{"server_type", "db_type", "dbtype", "database_type", "source_type"} {
		if s, ok := m[k].(string); ok && s != "" {
			if d := sqlmask.DialectFor(s); d != sqlmask.DialectUnknown {
				return d
			}
		}
	}
	return inherited
}

func maskWalk(v any, key string, pol dataPolicy, cls sqlmask.ColumnClass, d sqlmask.Dialect, st *modelMaskStats) any {
	switch x := v.(type) {
	case string:
		if key != "" && modelErrorKey.MatchString(key) {
			out, _ := sqlmask.ErrorText(x)
			return out
		}
		if (key != "" && chatSQLKey.MatchString(key)) || chatSQLStart.MatchString(x) {
			out, _ := maskStatement(x, pol, cls, d, st)
			return out
		}
		return x
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = maskWalk(e, key, pol, cls, d, st)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		rd := rowDialect(x, d)
		for k, e := range x {
			if s, ok := e.(string); ok && modelErrorKey.MatchString(k) {
				out[k], _ = sqlmask.ErrorText(s)
				continue
			}
			if s, ok := e.(string); ok && ((chatSQLKey.MatchString(k)) || chatSQLStart.MatchString(s)) {
				masked, sig := maskStatement(s, pol, cls, rd, st)
				out[k] = masked
				if len(sig) > 0 {
					out[k+"_signals"] = sig
				}
				continue
			}
			out[k] = maskWalk(e, k, pol, cls, rd, st)
		}
		return out
	}
	return v
}

// maskStatement: a single SQL text; the traces returned contain no values.
func maskStatement(s string, pol dataPolicy, cls sqlmask.ColumnClass, d sqlmask.Dialect, st *modelMaskStats) (string, []string) {
	if strings.TrimSpace(s) == "" {
		return s, nil
	}
	r := sqlmask.SmartDialect(s, cls, d)
	// The product's own pattern-based detections (Security dashboard: SQL injection exploitation/data/command/side channel/probing ...) are run on the unmasked
	// text; those that match are added as a "detector:<key>" trace (2.0.99). So the model also sees which detection the dashboard counts, beyond the masker's own pattern
	// check; it contains no values.
	r.Signals = append(r.Signals, productDetectorSignals(s)...)
	st.Statements++
	for _, x := range r.Signals {
		st.Signals[x] = true
	}
	if pol == dataStrict {
		return strictSummary(s, r), r.Signals
	}
	return r.SQL, r.Signals
}

// ticketMailSQL: a SQL statement in a person's ticket mail (2.0.139), with the product's masker (sqlmask) and the same three modes: open -> as is;
// smart -> only sensitive values are tokenised (sqlmask.SensitiveDialect: TCKN, e-mail, IBAN, card, phone, the value of a column with a sensitive class in the catalogue), the rest of the text as is; strict -> the strict-mode summary sent to the model (no SQL text). An unknown policy is counted as smart.
func ticketMailSQL(stmt, dbType, policy string, cls sqlmask.ColumnClass) string {
	if strings.TrimSpace(stmt) == "" {
		return stmt
	}
	d := sqlmask.DialectFor(dbType)
	switch dataPolicy(policy) {
	case dataOpen:
		return stmt
	case dataStrict:
		st := modelMaskStats{Signals: map[string]bool{}}
		out, _ := maskStatement(stmt, dataStrict, cls, d, &st)
		return out
	}
	return sqlmask.SensitiveDialect(stmt, cls, d).SQL
}

var (
	strictVerb    = regexp.MustCompile(`(?is)^\s*(?:/\*.*?\*/\s*|--[^\n]*\n\s*)*\(?\s*([A-Za-z_]+)`)
	strictObjects = regexp.MustCompile(`(?i)\b(?:from|join|into|update|table|exists)\s+((?:"[^"]+"|\[[^\]]+\]|` + "`[^`]+`" + `|[A-Za-z_][\w$#]*)(?:\.(?:"[^"]+"|\[[^\]]+\]|[A-Za-z_][\w$#]*))*)`)
)

// strictSummary: instead of SQL only the operation type, objects, length and traces (strict mode).
func strictSummary(s string, r sqlmask.SmartResult) string {
	verb := ""
	if m := strictVerb.FindStringSubmatch(s); m != nil {
		verb = strings.ToUpper(m[1])
	}
	seen := map[string]bool{}
	var objs []string
	for _, m := range strictObjects.FindAllStringSubmatch(r.SQL, -1) { // from the masked text: a "FROM x" embedded inside a value is not counted
		o := m[1]
		if !seen[strings.ToLower(o)] && !strings.HasPrefix(o, "<") {
			seen[strings.ToLower(o)] = true
			objs = append(objs, o)
		}
		if len(objs) >= 10 {
			break
		}
	}
	sort.Strings(objs)
	out := "<SQL withheld (strict): verb=" + orStr(verb, "?")
	if len(objs) > 0 {
		out += " objects=" + strings.Join(objs, ",")
	}
	out += " len=" + strconv.Itoa(len([]rune(s))) + " values=" + strconv.Itoa(r.Literals)
	if len(r.Signals) > 0 {
		out += " signals=" + strings.Join(r.Signals, ",")
	}
	return out + ">"
}

// maskingInfo: the summary added to the result (for the model and the user): the policy and the number of statements masked.
func maskingInfo(pol dataPolicy, st modelMaskStats) map[string]any {
	out := map[string]any{"policy": string(pol), "statements": st.Statements}
	switch pol {
	case dataSmart:
		out["note"] = "SQL values are replaced by type tokens ('<TCKN>', '<EMAIL>', <NUM>, '<TEXT len=N>'…); equal values share #n; attack traces are named in contains:/…_signals. Do not guess the hidden values."
	case dataStrict:
		out["note"] = "SQL text is withheld; only the operation, objects, length and attack signals are given. Do not guess the statements."
	}
	if len(st.Signals) > 0 {
		var sig []string
		for k := range st.Signals {
			sig = append(sig, k)
		}
		sort.Strings(sig)
		out["signals"] = sig
	}
	return out
}

// applyProviderDataPolicy: data_policy in the provider input (if given). A new provider and an old provider with no policy default to smart;
// only if mask_literals is given (an old client) the policy is derived from it. mask_literals is always kept consistent with the policy
// (open -> false), so old readers behave correctly.
func applyProviderDataPolicy(p *llmProvider, raw string, maskGiven bool) error {
	if strings.TrimSpace(raw) != "" {
		pol, ok := parseDataPolicy(raw)
		if !ok {
			return errLf("veri politikası geçersiz: %q (open, smart, strict)", "invalid data policy: %q (open, smart, strict)", raw)
		}
		p.Options.DataPolicy = string(pol)
	} else if maskGiven {
		p.Options.DataPolicy = ""
	} else if p.ID == 0 && p.Options.DataPolicy == "" {
		p.Options.DataPolicy = string(dataSmart)
	}
	p.MaskLiterals = p.dataPolicy() != dataOpen
	return nil
}

// maskResult: masks a chat tool's result with the provider's policy (the only call in assistant_chat.go).
func (ag *chatAgent) maskResult(ctx context.Context, v any) any {
	pol := ag.policy
	if pol == "" {
		pol = dataOpen
		if ag.mask {
			pol = dataSmart
		}
	}
	out, _ := maskForModel(ctx, v, pol)
	return out
}

// mcpMaskingHint: the sentence added to tool descriptions (according to the key's policy).
func mcpMaskingHint(pol dataPolicy) string {
	switch pol {
	case dataSmart:
		return " Data policy of this key: smart masking — SQL values in results are type tokens ('<TCKN>', '<EMAIL>', <NUM>, '<TEXT len=N contains: …>'); equal values share #n. Do not guess hidden values."
	case dataStrict:
		return " Data policy of this key: strict — SQL text is withheld (operation, objects, length and attack signals only). Do not guess statements."
	}
	return ""
}

// mcpKeyPolicyInput: the policy on key creation/editing (smart if empty); only an administrator can choose open.
func mcpKeyPolicyInput(w http.ResponseWriter, u *auth.User, raw string) (dataPolicy, bool) {
	if strings.TrimSpace(raw) == "" {
		return dataSmart, true
	}
	pol, ok := parseDataPolicy(raw)
	if !ok {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("veri politikası geçersiz (open, smart, strict)", "invalid data policy (open, smart, strict)"))
		return "", false
	}
	if pol == dataOpen && auth.NormalizeRole(u.Role) != auth.RoleAdmin {
		writeJSONErrorLoc(w, http.StatusForbidden, L("maskesiz (açık) veri politikasını yalnız yönetici seçebilir", "only an administrator can choose the open (unmasked) data policy"))
		return "", false
	}
	return pol, true
}

// withDataPolicyScope: in a scope array of the form {a,b} writes the data:* scope according to the policy (removes it for smart).
func withDataPolicyScope(scopes string, pol dataPolicy) string {
	var keep []string
	for _, s := range pgTextArray(scopes) {
		if s != "" && !strings.HasPrefix(s, mcpKeyScopePrefix) {
			keep = append(keep, s)
		}
	}
	if pol != dataSmart {
		keep = append(keep, mcpKeyScopePrefix+string(pol))
	}
	return "{" + strings.Join(keep, ",") + "}"
}

// productDetectorSignals: the SQL text regular expressions of the pattern-based security detections (securityDetectors, Basis "pattern") are run
// in Go. If all of a detection's text patterns match, "detector:<key>" is returned (non-text conditions such as failure are not known here;
// the trace means "the dashboard's pattern matches"). ClickHouse re2 and Go regexp share the same syntax; a pattern that cannot be compiled is skipped.
func productDetectorSignals(sql string) []string {
	var out []string
	for _, d := range secPatternDetectors() {
		ok := len(d.res) > 0
		for _, re := range d.res {
			if !re.MatchString(sql) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, "detector:"+d.key)
		}
	}
	return out
}

type secPatternDetector struct {
	key string
	res []*regexp.Regexp
}

var secPatternDetectorsOnce = sync.OnceValue(func() []secPatternDetector {
	var out []secPatternDetector
	for _, d := range securityDetectors {
		if d.Basis != "pattern" || d.pred == nil {
			continue
		}
		q := &secQB{}
		func() {
			defer func() { _ = recover() }()
			d.pred(q, "1")
		}()
		var res []*regexp.Regexp
		for _, a := range q.args {
			p, ok := a.(string)
			if !ok {
				continue
			}
			re, err := regexp.Compile(p)
			if err != nil {
				res = nil
				break
			}
			res = append(res, re)
		}
		if len(res) > 0 {
			out = append(out, secPatternDetector{key: d.Key, res: res})
		}
	}
	return out
})

func secPatternDetectors() []secPatternDetector { return secPatternDetectorsOnce() }

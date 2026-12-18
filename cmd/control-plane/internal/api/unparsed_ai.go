// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Parsing rule from an unrecognised log pattern: pieces selected with the mouse -> regular expression, and the "Parse with AI" suggestion (2.0.105).
//
// Selection model: the sample line is split into ordered pieces ([{text, name}]); their concatenation is the line itself. A piece with a name is a field
// (a (?P<name>...) group), a piece without a name is a constant. Variable values in constant pieces (number, IP, time...) are generalised with narrow
// classes such as pattern markers, the rest is escaped. The class of a field piece comes from the type of its value (IP -> IPv4, number -> \d+ ...); if it has no type,
// the shortest text up to the next constant piece (.+?) or up to the end of the line (.*). The expression is anchored with ^...$.
// (A piece list instead of positions: so the browser's UTF-16 positions and Go's byte positions do not get mixed up.)
//
// AI suggestion: the pattern + at most 5 samples go to the local model (or to the active large model if its data policy is "open"); the model says what the log is,
// the proposed action (parse / ignore as noise / leave) and the VALUES of the fields (not positions). The suggestion is not saved; it is first
// validated deterministically: every value must be found in the sample, its type must fit (an IP really is an IP, a time can be parsed), the generated expression must match the
// lines in the group. If it cannot be validated it falls back to a rule-based (key=value, IP, timestamp) suggestion and this is stated explicitly.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/llm"
)

type spanPiece struct {
	Text string `json:"text"`
	Name string `json:"name,omitempty"`
	// Stop: the characters that end the value in a key=value split (pair separator, e.g. " " or ","); if the value has no type, the class [^stop]+.
	Stop string `json:"stop,omitempty"`
	// Quote: the quote character if the value is quoted (the quotes stay in the constant piece; the class also covers an escaped quote).
	Quote string `json:"quote,omitempty"`
	// Why: why the field was suggested (filled only in a suggestion).
	Why        *Loc `json:"why,omitempty"`
	Confidence int  `json:"confidence,omitempty"`
}

var reIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// maskTailTemplate: a pattern without header protection (for constant pieces in the middle of a line).
func maskTailTemplate(s string) string {
	for i, m := range tplMasks {
		repl := m.wrap + tplMarker(m.typ) + m.wrap
		if m.pre {
			repl = "${1}" + repl
		}
		s = tplMasksCompiled[i].ReplaceAllString(s, repl)
	}
	return s
}

// valueClass: if the whole field value fits a variable type, the class of that type.
func valueClass(v string) string {
	t := maskTailTemplate(v)
	if m := tplMarkerRe.FindStringSubmatch(t); m != nil && m[0] == t {
		return tplClass(m[1])
	}
	return ""
}

// buildSpanRegex: a regular expression from the pieces. The error text is shown to the user.
func buildSpanRegex(pieces []spanPiece) (string, error) {
	if len(pieces) == 0 {
		return "", errL("örnek satır boş", "the sample line is empty")
	}
	var b strings.Builder
	b.WriteString("^")
	names := map[string]bool{}
	fields := 0
	for i, p := range pieces {
		if p.Name == "" {
			if p.Text == "" {
				continue
			}
			typed := maskTailTemplate(p.Text)
			if i == 0 {
				typed = maskLineTemplate(p.Text)
			}
			for _, tp := range templatePartsOf(typed) {
				if tp.Var != "" {
					b.WriteString(tplClass(tp.Var))
				} else {
					b.WriteString(regexp.QuoteMeta(tp.Text))
				}
			}
			continue
		}
		if !reIdent.MatchString(p.Name) || strings.HasPrefix(p.Name, "_") {
			return "", errLf("alan adı %q geçersiz: harf, rakam ve alt çizgi; harfle başlamalı", "field name %q is invalid: letters, digits and underscore; must start with a letter", p.Name)
		}
		if names[p.Name] {
			return "", errLf("%q adı iki kez kullanıldı", "the name %q is used twice", p.Name)
		}
		if p.Text == "" {
			return "", errLf("%q alanı boş", "field %q is empty", p.Name)
		}
		names[p.Name] = true
		fields++
		cls := valueClass(p.Text)
		if p.Quote == `"` || p.Quote == "'" {
			cls = `(?:[^` + p.Quote + `\\]|\\.)*`
		} else if cls == "" && p.Stop != "" {
			cls = `[^` + regexp.QuoteMeta(p.Stop) + `]+`
		}
		if cls == "" {
			nextLit := false
			for _, q := range pieces[i+1:] {
				if q.Name != "" {
					break
				}
				if q.Text != "" {
					nextLit = true
					break
				}
			}
			if nextLit {
				cls = `.+?`
			} else {
				cls = `.*`
			}
		}
		fmt.Fprintf(&b, "(?P<%s>%s)", p.Name, cls)
	}
	b.WriteString("$")
	if fields == 0 {
		return "", errL("en az bir alan seçin", "select at least one field")
	}
	re := b.String()
	if len(re) > policyRegexMax {
		return "", errLf("düzenli ifade çok uzun (%d bayt, en çok %d)", "the regular expression is too long (%d bytes, at most %d)", len(re), policyRegexMax)
	}
	if _, err := regexp.Compile(re); err != nil {
		return "", errLf("düzenli ifade derlenemedi: %v", "the regular expression could not be compiled: %v", err)
	}
	return re, nil
}

// piecesFromValues: finds the field values in the sample line from left to right and turns them into pieces. A value that is not found or that overlaps is dropped (problems).
func piecesFromValues(sample string, fields []aiField) ([]spanPiece, []aiField) {
	type hit struct {
		at, end int
		f       int
	}
	var hits []hit
	used := make([]bool, len(sample)+1)
	for i := range fields {
		f := &fields[i]
		v := f.Value
		if v == "" {
			f.Problem = "value_empty"
			continue
		}
		idx := -1
		for from := 0; from <= len(sample)-len(v); {
			j := strings.Index(sample[from:], v)
			if j < 0 {
				break
			}
			j += from
			free := true
			for k := j; k < j+len(v); k++ {
				if used[k] {
					free = false
					break
				}
			}
			if free {
				idx = j
				break
			}
			from = j + 1
		}
		if idx < 0 {
			if strings.Contains(sample, v) {
				f.Problem = "overlaps_other_field" // the value is in the sample but inside another field (e.g. verb=UPDATE, sql is already selected)
			} else {
				f.Problem = "value_not_in_sample"
			}
			continue
		}
		for k := idx; k < idx+len(v); k++ {
			used[k] = true
		}
		hits = append(hits, hit{idx, idx + len(v), i})
	}
	// Left to right
	for i := 1; i < len(hits); i++ {
		for j := i; j > 0 && hits[j].at < hits[j-1].at; j-- {
			hits[j], hits[j-1] = hits[j-1], hits[j]
		}
	}
	var out []spanPiece
	pos := 0
	for _, h := range hits {
		if h.at > pos {
			out = append(out, spanPiece{Text: sample[pos:h.at]})
		}
		f := fields[h.f]
		p := spanPiece{Text: sample[h.at:h.end], Name: f.Name, Confidence: f.Confidence}
		if f.WhyLoc != nil {
			p.Why = f.WhyLoc
		} else if f.Why != "" {
			w := L(f.Why, f.Why)
			p.Why = &w
		}
		out = append(out, p)
		pos = h.end
	}
	if pos < len(sample) {
		out = append(out, spanPiece{Text: sample[pos:]})
	}
	return out, fields
}

// fieldTypeProblem: if the field's name expects a type the value must fit that type (an IP really is an IP, a port is a number, a time can be parsed).
func fieldTypeProblem(name, v string) string {
	switch name {
	case "client_ip", "server_ip":
		if net.ParseIP(strings.Trim(v, "[]")) == nil {
			return "not_an_ip"
		}
	case "client_port", "server_port":
		for _, c := range v {
			if c < '0' || c > '9' {
				return "not_a_port"
			}
		}
	case "time":
		if !parsesAsTime(v) {
			return "not_a_time"
		}
	}
	return ""
}

var timeLayouts = []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04:05.000", "2006-01-02T15:04:05", "Jan _2 15:04:05", "Jan 2 15:04:05", "02/Jan/2006:15:04:05 -0700", "2006/01/02 15:04:05"}

func parsesAsTime(v string) bool {
	v = strings.TrimSpace(v)
	for _, l := range timeLayouts {
		if _, err := time.Parse(l, v); err == nil {
			return true
		}
	}
	// epoch saniye/milisaniye
	if len(v) == 10 || len(v) == 13 {
		for _, c := range v {
			if c < '0' || c > '9' {
				return false
			}
		}
		return true
	}
	return false
}

// ---- rule-based suggestion ----

var (
	reKVTok   = regexp.MustCompile(`(?:^|[\s|;,&\t])"?([A-Za-z_@][\w.@-]*)"?=("[^"]*"|'[^']*'|[^\s|;,&\t]+)`)
	reIPv4Tok = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	reTSTok   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`)
)

// spanSynonyms: the target column from the key name (a short form of parseWizardLib.SYNONYMS in the UI).
var spanSynonyms = map[string]string{
	"time": "time", "timestamp": "time", "ts": "time", "date": "time", "datetime": "time", "eventtime": "time",
	"dbuser": "db_user", "user": "db_user", "username": "db_user", "usr": "db_user", "login": "db_user", "account": "db_user",
	"osuser": "os_user", "clientip": "client_ip", "src": "client_ip", "srcip": "client_ip", "sourceip": "client_ip", "remoteip": "client_ip", "ip": "client_ip",
	"clientport": "client_port", "srcport": "client_port", "spt": "client_port",
	"clienthost": "client_hostname", "clienthostname": "client_hostname", "workstation": "client_hostname",
	"serverip": "server_ip", "dst": "server_ip", "dstip": "server_ip", "dbip": "server_ip",
	"serverport": "server_port", "dstport": "server_port", "dpt": "server_port", "port": "server_port",
	"serverhost": "server_hostname", "dbhost": "server_hostname",
	"dbname": "db_name", "db": "db_name", "database": "db_name", "schema": "db_name",
	"program": "source_program", "app": "source_program", "application": "source_program", "appname": "source_program",
	"sessionid": "session_id", "session": "session_id", "sess": "session_id", "connectionid": "session_id", "connid": "session_id",
	"sql": "sql", "query": "sql", "statement": "sql", "stmt": "sql", "sqltext": "sql", "command": "sql",
	"verb": "verb", "action": "verb", "operation": "verb", "op": "verb",
	"object": "objects", "objects": "objects", "table": "objects",
	"severity": "severity", "level": "severity", "error": "error", "err": "error", "reason": "error",
	"service": "service_name", "servicename": "service_name", "instance": "service_name",
}

func normKey(k string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(k))
}

// Target column names (aiField.Name; not a notification field).
const (
	colTime     = "time"
	colClientIP = "client_ip"
)

// ruleBasedFields: a field suggestion from key=value pairs (known keys), IP and timestamp.
func ruleBasedFields(sample string) []aiField {
	var out []aiField
	taken := map[string]bool{}
	for _, m := range reKVTok.FindAllStringSubmatch(sample, -1) {
		t, ok := spanSynonyms[normKey(m[1])]
		if !ok || taken[t] {
			continue
		}
		v := strings.Trim(m[2], `"'`)
		if v == "" || fieldTypeProblem(t, v) != "" {
			continue
		}
		taken[t] = true
		why := L(fmt.Sprintf("%s= anahtarı %s sütununun bilinen adlarından", m[1], t), fmt.Sprintf("the key %s= is a known name for the %s column", m[1], t))
		out = append(out, aiField{Name: t, Value: v, Confidence: 70, WhyLoc: &why, Rule: true})
	}
	if !taken["time"] {
		if v := reTSTok.FindString(sample); v != "" && parsesAsTime(v) {
			taken["time"] = true
			why := L("ISO zaman damgası", "ISO timestamp")
			out = append(out, aiField{Name: colTime, Value: v, Confidence: 60, WhyLoc: &why, Rule: true})
		}
	}
	if !taken["client_ip"] {
		if v := reIPv4Tok.FindString(sample); v != "" && net.ParseIP(v) != nil {
			why := L("satırdaki ilk IP adresi (istemci mi sunucu mu, siz doğrulayın)", "the first IP address in the line (client or server? please check)")
			out = append(out, aiField{Name: colClientIP, Value: v, Confidence: 40, WhyLoc: &why, Rule: true})
		}
	}
	return out
}

// ---- AI suggestion (active large model only; 2.0.105 decision) ----
//
// In a lab trial the local 4B model took 87-277 s per pattern (CPU); user and coordinator decision: the parsing suggestion is made ONLY with the active large
// model, the local model is never called. If there is no large model the rule-based suggestion (key=value / JSON keys, IP, timestamp,
// type check) is shown.
//
// Privacy (default): only the PATTERN goes to the model; variable pieces are numbered type markers (<NUM#1>, <IP#2>, <STR#3> ...), constant text and
// key names as they are. No sample line value goes. If "also send sample lines" is chosen in the request, the provider's data policy applies:
// open -> the line as it is, smart -> values masked (sqlmask.Smart), strict -> no sample is sent. The text to be sent is shown first (dry_run).
// The model points to a field either by numbered marker (token) or by constant text in the pattern (literal); the value is taken from that piece of the sample line
// and validated deterministically (type, name repetition, whether the expression matches the samples); if not validated it falls back to the rule-based suggestion.

type aiField struct {
	Name       string `json:"name"`
	Value      string `json:"value"`
	Confidence int    `json:"confidence"`
	Why        string `json:"why,omitempty"`
	WhyLoc     *Loc   `json:"why_loc,omitempty"` // bilingual explanation of the rule-based suggestion
	Problem    string `json:"problem,omitempty"` // value_not_in_sample | not_an_ip | bad_token | ...
	Rule       bool   `json:"rule,omitempty"`    // rule-based (not AI)
}

// aiModelField: a field of the model: token (the <TYPE#n> number in the pattern) or literal (the constant text in the pattern) or (if samples were sent) value.
type aiModelField struct {
	Name       string `json:"name"`
	Token      int    `json:"token"`
	Literal    string `json:"literal"`
	Value      string `json:"value"`
	Confidence int    `json:"confidence"`
	Why        string `json:"why"`
}

type aiParseAnswer struct {
	Kind         string         `json:"kind"`
	Product      string         `json:"product"`
	Action       string         `json:"action"`
	ActionReason string         `json:"action_reason"`
	Fields       []aiModelField `json:"fields"`
}

type aiParseResult struct {
	Kind         string      `json:"kind,omitempty"`
	Product      string      `json:"product,omitempty"`
	Action       string      `json:"action,omitempty"` // parse | ignore | keep
	ActionReason string      `json:"action_reason,omitempty"`
	Fields       []aiField   `json:"fields"`
	Pieces       []spanPiece `json:"pieces"`
	Regex        string      `json:"regex,omitempty"`
	RegexError   string      `json:"regex_error,omitempty"`
	GroupTotal   uint64      `json:"group_total"`
	GroupMatched uint64      `json:"group_matched"`
	SampleMatch  int         `json:"sample_matched"`
	Samples      int         `json:"samples"`
	Fallback     bool        `json:"fallback"`
	FallbackWhy  *Loc        `json:"fallback_reason,omitempty"`
	Model        *llmUse     `json:"model,omitempty"`
	AIError      string      `json:"ai_error,omitempty"`
	// Large model status and the text that goes to the model (in dry_run only these are filled).
	ProviderActive bool   `json:"provider_active"`
	Provider       string `json:"provider,omitempty"`
	DataPolicy     string `json:"data_policy,omitempty"`
	SamplesAllowed bool   `json:"samples_allowed"` // samples cannot be sent under the strict policy
	Sent           string `json:"sent,omitempty"`
	Called         bool   `json:"called"` // whether the model was really called
}

var aiTargetNames = []string{"time", "db_user", "os_user", "app_user_name", "client_ip", "client_port", "client_hostname", "server_ip", "server_port",
	"server_hostname", "server_type", "service_name", "db_name", "source_program", "session_id", "sql", "verb", "objects", "severity", "error"}

func aiParseSchema() json.RawMessage {
	enum, _ := json.Marshal(aiTargetNames)
	return json.RawMessage(fmt.Sprintf(`{"type":"object","required":["kind","action","fields"],"properties":{
"kind":{"type":"string","maxLength":80},"product":{"type":"string","maxLength":60},"action":{"type":"string","enum":["parse","ignore","keep"]},"action_reason":{"type":"string","maxLength":220},
"fields":{"type":"array","maxItems":8,"items":{"type":"object","required":["name"],"properties":{"name":{"type":"string","enum":%s},
"token":{"type":"integer"},"literal":{"type":"string"},"value":{"type":"string"},"confidence":{"type":"integer"},"why":{"type":"string","maxLength":100}}}}}}`, enum))
}

const aiParseSystem = `You are a log-format analyst inside a data activity monitoring product. You get ONE log format as a template: fixed text is shown as is, every variable part is a numbered typed placeholder like <NUM#1>, <IP#2>, <TS#3>, <STR#4> (quoted value), <VAL#5> (unquoted value after =), <ID#6>, <UUID#7>, <HEX#8>. Sometimes a few sample lines follow (their values may be masked).
Decide:
- kind: what the log is in a few words (e.g. "MySQL general log", "Linux auditd", "Guardium violation (JSON)", "synthetic test/probe traffic").
- product: vendor/product guess or "unknown".
- action: "parse" if it records database activity worth keeping as events; "ignore" if it is noise (health checks, probes, test traffic, heartbeats, debug chatter); "keep" if unsure.
- action_reason: ONE short sentence (at most 25 words).
- fields: only when action is "parse". For each useful column give the column name and WHERE its value is: "token" = the number after # of the placeholder that holds the value (preferred), or "literal" = the exact fixed text from the template when the value is not a placeholder. Each column name at most ONCE, at most 8 fields, confidence 0-100, why: a few words.
Column meanings: db_user = database account/login name; os_user = operating-system user; session_id = a session/connection number or id (never a user name); time = a full date-time (never the syslog "<134>" priority); sql = SQL statement text only; db_name = database/schema name; client_ip / server_ip = IP addresses; server_hostname = database server host; source_program = client program/application; verb = SQL command word; error = error text.
Do not map syslog header parts (the "<NNN>" priority) or format markers (LEEF/CEF version, vendor, product) to columns.
Answer with the JSON object only. Write kind, action_reason and why in %s.`

// modelTemplate: the form of the pattern that goes to the model (numbered type markers) and the types in marker order.
func modelTemplate(typed string) (string, []string) {
	var b strings.Builder
	var types []string
	for _, p := range templatePartsOf(typed) {
		if p.Var != "" {
			types = append(types, p.Var)
			fmt.Fprintf(&b, "<%s#%d>", p.Var, len(types))
		} else {
			b.WriteString(p.Text)
		}
	}
	return b.String(), types
}

// varSpans: the positions (bytes) of the pattern's variables in the sample line, in order. nil if the line does not fit the pattern.
func varSpans(typed, sample string) [][2]int {
	var b strings.Builder
	b.WriteString("^")
	n := 0
	for _, p := range templatePartsOf(typed) {
		if p.Var != "" {
			b.WriteString("(" + tplClass(p.Var) + ")")
			n++
		} else {
			b.WriteString(regexp.QuoteMeta(p.Text))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	m := re.FindStringSubmatchIndex(sample)
	if m == nil {
		return nil
	}
	out := make([][2]int, n)
	for i := 0; i < n; i++ {
		out[i] = [2]int{m[2+2*i], m[3+2*i]}
	}
	return out
}

func aiParsePrompt(mtpl string, types []string, samples []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Template:\n%s\n\nPlaceholders:", trunc(mtpl, 1500))
	for i, t := range types {
		fmt.Fprintf(&b, " #%d=%s", i+1, t)
	}
	if len(samples) > 0 {
		b.WriteString("\n\nSample lines:\n")
		for i, s := range samples {
			fmt.Fprintf(&b, "%d) %s\n", i+1, trunc(s, 500))
		}
	}
	return b.String()
}

// parseAIAnswer: first the whole object, otherwise between the first "{" and the last "}" (tolerance for code fences / a preamble).
func parseAIAnswer(text string) (aiParseAnswer, bool) {
	var a aiParseAnswer
	t := strings.TrimSpace(text)
	if json.Unmarshal([]byte(t), &a) == nil && a.Action != "" {
		return a, true
	}
	if i, j := strings.Index(t, "{"), strings.LastIndex(t, "}"); i >= 0 && j > i {
		if json.Unmarshal([]byte(t[i:j+1]), &a) == nil && a.Action != "" {
			return a, true
		}
	}
	return aiParseAnswer{}, false
}

// aiProviderInfo: the active large model (Enterprise + active provider + valid configuration) and the data policy.
type aiProviderInfo struct {
	Active bool
	Name   string
	Policy dataPolicy
}

// aiCompleteFunc: goes ONLY to the active large model (fake in tests).
type aiCompleteFunc func(ctx context.Context, req llm.Request) (llm.Response, llmUse, error)

func (pm *PolicyManager) aiProvider(ctx context.Context) aiProviderInfo {
	if pm.aiProviderFn != nil {
		return pm.aiProviderFn(ctx)
	}
	if pm.assistant == nil || !enterpriseOn() {
		return aiProviderInfo{}
	}
	act, prov := pm.assistant.activeLLM(ctx)
	if act == nil || prov == nil {
		return aiProviderInfo{}
	}
	return aiProviderInfo{Active: true, Name: act.Name, Policy: act.dataPolicy()}
}

// largeModelComplete: calls the active large model; it NEVER falls back to the local model.
func (s *AssistantService) largeModelComplete(ctx context.Context, req llm.Request) (llm.Response, llmUse, error) {
	act, prov := s.activeLLM(ctx)
	if act == nil || prov == nil {
		return llm.Response{}, llmUse{}, errL("etkin büyük model yok", "no active large model")
	}
	resp, err := prov.Chat(ctx, req)
	use := llmUse{Source: "external", Provider: act.Name, Kind: string(act.Kind), Model: orStr(resp.Model, act.Model)}
	return resp, use, err
}

// samplesForModel: the form of the sample lines that goes to the model (with the provider's data policy): open -> as is; smart -> the values of every line are turned into type
// markers (<NUM>, <IP>, <VAL>, <STR> ...: number, IP, time, id, values after = and :, quoted text); strict -> not sent.
// In smart the constant word differences between lines are visible, the values are not.
func samplesForModel(samples []string, pol dataPolicy) []string {
	switch pol {
	case dataOpen:
		return samples
	case dataStrict:
		return nil
	}
	out := make([]string, 0, len(samples))
	for _, s := range samples {
		out = append(out, tplMarkerRe.ReplaceAllString(maskLineTemplate(s), "<$1>"))
	}
	return out
}

// validateProposal: finds the fields in the sample, checks their types, builds the expression and counts it on the samples. If no valid field remains, ok=false.
func validateProposal(sample string, samples []string, fields []aiField) (pieces []spanPiece, checked []aiField, re string, reErr string, sampleMatch int, ok bool) {
	var good []aiField
	seen := map[string]bool{}
	for _, f := range fields {
		f.Name = strings.TrimSpace(f.Name)
		switch {
		case f.Problem != "":
		case !reIdent.MatchString(f.Name):
			f.Problem = "bad_name"
		case seen[f.Name]:
			f.Problem = "duplicate_name"
		default:
			if p := fieldTypeProblem(f.Name, f.Value); p != "" {
				f.Problem = p
			}
		}
		checked = append(checked, f)
		if f.Problem == "" {
			seen[f.Name] = true
			good = append(good, f)
		}
	}
	pieces, placed := piecesFromValues(sample, good)
	for _, p := range placed {
		if p.Problem != "" {
			for i := range checked {
				if checked[i].Name == p.Name && checked[i].Value == p.Value && checked[i].Problem == "" {
					checked[i].Problem = p.Problem
				}
			}
		}
	}
	named := 0
	for _, p := range pieces {
		if p.Name != "" {
			named++
		}
	}
	if named == 0 {
		return pieces, checked, "", "", 0, false
	}
	r, err := buildSpanRegex(pieces)
	if err != nil {
		return pieces, checked, "", err.Error(), 0, false
	}
	cre := regexp.MustCompile(r)
	for _, s := range samples {
		if cre.MatchString(s) {
			sampleMatch++
		}
	}
	return pieces, checked, r, "", sampleMatch, sampleMatch > 0 && sampleMatch*2 >= len(samples)
}

type aiParseRequest struct {
	Typed       string   `json:"typed_template"`
	Samples     []string `json:"samples"`
	Lang        string   `json:"lang"`
	NoAI        bool     `json:"no_ai"`        // rule-based suggestion only
	SendSamples bool     `json:"send_samples"` // send the sample lines too (with the provider's data policy)
	DryRun      bool     `json:"dry_run"`      // do not call the model: status and the text to be sent
}

// UnparsedAIParseHandler: POST /api/v1/system/unparsed/ai-parse -> suggestion (not saved). Arrays are never null.
func (pm *PolicyManager) UnparsedAIParseHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req aiParseRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil || len(req.Samples) == 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek: en az bir örnek satır gerekli", "invalid request: at least one sample line is required"))
		return
	}
	if len(req.Samples) > 5 {
		req.Samples = req.Samples[:5]
	}
	if req.Typed == "" {
		req.Typed = maskLineTemplate(req.Samples[0])
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	if req.DryRun {
		auth.SuppressRequestAudit(r) // dry run: shows what would be sent, calls no model and changes nothing
	}
	res := pm.aiParse(ctx, req)
	if pm.Repo != nil && pm.Repo.Conn != nil && res.Regex != "" {
		re2 := namedGroupRe.ReplaceAllString(res.Regex, "(")
		if t, m, err := pm.groupMatchCount(ctx, req.Typed, re2); err == nil {
			res.GroupTotal, res.GroupMatched = t, m
		}
	}
	if res.Fields == nil {
		res.Fields = []aiField{}
	}
	if res.Pieces == nil {
		res.Pieces = []spanPiece{}
	}
	if res.Called {
		pm.auditReq(r, AuditCatConfig, "unparsed_ai_parse", "success", "llm_provider", res.Provider,
			map[string]any{"template_bytes": len(req.Typed), "samples_sent": req.SendSamples && res.SamplesAllowed, "data_policy": res.DataPolicy})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (pm *PolicyManager) aiParse(ctx context.Context, req aiParseRequest) aiParseResult {
	sample := req.Samples[0]
	if req.Typed == "" {
		req.Typed = maskLineTemplate(sample)
	}
	res := aiParseResult{Samples: len(req.Samples)}
	prov := pm.aiProvider(ctx)
	res.ProviderActive, res.Provider, res.DataPolicy = prov.Active, prov.Name, string(prov.Policy)
	res.SamplesAllowed = prov.Active && prov.Policy != dataStrict
	lang := "Turkish"
	if req.Lang == "en" {
		lang = "English"
	}
	mtpl, types := modelTemplate(req.Typed)
	var sent []string
	if req.SendSamples && res.SamplesAllowed {
		sent = samplesForModel(req.Samples, prov.Policy)
	}
	prompt := aiParsePrompt(mtpl, types, sent)
	res.Sent = prompt

	ruleFallback := func(why Loc) aiParseResult {
		fields := ruleBasedFields(sample)
		pieces, checked, re, reErr, sm, _ := validateProposal(sample, req.Samples, fields)
		out := res
		out.Fields, out.Pieces, out.Regex, out.RegexError, out.SampleMatch = checked, pieces, re, reErr, sm
		out.Fallback, out.FallbackWhy = true, &why
		if len(checked) == 0 {
			out.Pieces = []spanPiece{{Text: sample}}
		}
		return out
	}
	if req.DryRun {
		return res
	}
	if req.NoAI {
		return ruleFallback(L("Kurala dayalı öneri (AI kullanılmadı).", "Rule-based suggestion (AI not used)."))
	}
	if !prov.Active || pm.aiComplete == nil {
		return ruleFallback(L("Etkin büyük model yok: kurala dayalı öneri gösteriliyor. Büyük model tanımlayın: Ayarlar → Asistan.",
			"No large model is active: showing rule-based suggestions. Add one in Settings → Assistant."))
	}
	lr := llm.Request{System: fmt.Sprintf(aiParseSystem, lang), Messages: []llm.Message{{Role: "user", Content: prompt}},
		JSONSchema: aiParseSchema(), SchemaName: "log_parse_proposal", MaxTokens: 700, Temperature: 0}
	resp, use, err := pm.aiComplete(ctx, lr)
	res.Called = true
	res.Model = &use
	if err != nil {
		out := ruleFallback(L("Büyük model yanıt vermedi; kurala dayalı öneri gösteriliyor.", "The large model did not answer; showing rule-based suggestions."))
		out.Model, out.AIError = &use, err.Error()
		return out
	}
	ans, ok := parseAIAnswer(resp.Text)
	if !ok {
		out := ruleFallback(L("Büyük modelin yanıtı okunamadı; kurala dayalı öneri gösteriliyor.", "The large model's answer could not be read; showing rule-based suggestions."))
		out.Model = &use
		return out
	}
	res.Kind, res.Product, res.Action, res.ActionReason = ans.Kind, ans.Product, ans.Action, ans.ActionReason
	if ans.Action != "parse" || len(ans.Fields) == 0 {
		out := ruleFallback(L("AI ayrıştırma önermedi; alanlar kurala dayalı.", "The AI did not suggest parsing; fields are rule-based."))
		out.Kind, out.Product, out.Action, out.ActionReason, out.Model = ans.Kind, ans.Product, ans.Action, ans.ActionReason, &use
		out.Fallback, out.FallbackWhy = false, nil
		return out
	}
	// Turn the model fields into values in the sample line: token -> the variable's piece in the sample; literal -> must be in the pattern's constant text.
	spans := varSpans(req.Typed, sample)
	var literalText strings.Builder
	for _, p := range templatePartsOf(req.Typed) {
		literalText.WriteString(p.Text)
		literalText.WriteString("\x00")
	}
	var fields []aiField
	for _, mf := range ans.Fields {
		f := aiField{Name: mf.Name, Confidence: mf.Confidence, Why: mf.Why}
		if f.Confidence < 0 || f.Confidence > 100 {
			f.Confidence = 50
		}
		switch {
		case mf.Token > 0:
			if spans == nil || mf.Token > len(spans) {
				f.Problem = "bad_token"
			} else {
				f.Value = sample[spans[mf.Token-1][0]:spans[mf.Token-1][1]]
			}
		case strings.TrimSpace(mf.Literal) != "":
			if !strings.Contains(literalText.String(), mf.Literal) {
				f.Value, f.Problem = mf.Literal, "value_not_in_sample"
			} else {
				f.Value = mf.Literal
			}
		case mf.Value != "" && len(sent) > 0 && prov.Policy == dataOpen:
			f.Value = mf.Value // samples were sent in the clear: the value is searched in the sample
		default:
			f.Problem = "bad_token"
		}
		fields = append(fields, f)
	}
	pieces, checked, re, reErr, sm, valid := validateProposal(sample, req.Samples, fields)
	if !valid {
		out := ruleFallback(L("AI'ın önerdiği alanlar doğrulanamadı (işaret numarası/değer örnekte yok, türü uymuyor ya da ifade örnekleri eşlemiyor); kurala dayalı öneri gösteriliyor. AI'ın önerisi aşağıda.",
			"The AI's fields did not validate (placeholder/value not in the sample, wrong type, or the pattern does not match the samples); showing rule-based suggestions. The AI's proposal is listed below."))
		out.Kind, out.Product, out.Action, out.ActionReason, out.Model = ans.Kind, ans.Product, ans.Action, ans.ActionReason, &use
		out.Fields = append(checked, out.Fields...)
		return out
	}
	res.Fields, res.Pieces, res.Regex, res.RegexError, res.SampleMatch = checked, pieces, re, reErr, sm
	return res
}

type spanRegexRequest struct {
	Pieces []spanPiece `json:"pieces"`
	Typed  string      `json:"typed_template"`
}

// UnparsedSpanRegexHandler: POST /api/v1/system/unparsed/span-regex {pieces, typed_template} -> {regex, group_total, group_matched} ya da {error}.
func (pm *PolicyManager) UnparsedSpanRegexHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req spanRegexRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek", "invalid request"))
		return
	}
	out := map[string]any{}
	re, err := buildSpanRegex(req.Pieces)
	if err != nil {
		out["error"] = err.Error()
	} else {
		out["regex"] = re
		if req.Typed != "" && pm.Repo != nil && pm.Repo.Conn != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			if t, m, err := pm.groupMatchCount(ctx, req.Typed, namedGroupRe.ReplaceAllString(re, "(")); err == nil {
				out["group_total"], out["group_matched"] = t, m
			} else {
				out["count_error"] = err.Error()
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

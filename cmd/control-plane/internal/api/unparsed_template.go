// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Unrecognised logs -> pattern (template) groups (2.0.105, user: "the same lines whose number changes look like 100 different lines; show the ones of the same
// format as a single line with *, so that I can ignore them all at once").
//
// Pattern: the variable pieces of the line (number, IP, UUID, timestamp, quoted value after = or :, long hexadecimal) are replaced by a
// marker that states their type (⟨NUM⟩, ⟨IP⟩...). On screen every marker appears as "*". The same operation is done in two places and the results are the same:
//   - In ClickHouse (unparsedTemplateExpr): to group the whole queue by pattern (45 thousand+ lines in one query, nothing is written to the line).
//   - In Go (maskLineTemplate): for unit tests, for the pattern from a sample line and for the "exactly this format" regular expression from a pattern.
// The patterns are RE2 (the regexps of ClickHouse and Go apply the same syntax, \b included, with an ASCII word boundary).
//
// The <PRI>VERSION part of the syslog header ("<134>1") goes into the pattern as it is: severity/facility counts as a separate format, and "1", the version number, is not a number.
//
// The "ignore the ones in this pattern" rule is generated from the pattern (unparsedTemplateRegex): anchored with ^...$, constant parts escaped, every marker is the narrow class of its
// own type (⟨NUM⟩ -> \d+(?:\.\d+)?, ⟨IP⟩ -> IPv4 ...). It is not a "contains" match: lines of another format do not match.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

type tplMask struct {
	typ string // marker name (⟨typ⟩)
	re  string // RE2 deseni
	// pre: whether there is a capture group kept at the start of the match (the "=" / ":" and space for quoted values). If there is, group 1 is kept and the marker comes after it.
	pre bool
	// wrap: the constant written around the marker (the quotes for quoted values).
	wrap string
	cls  string // the class that takes the marker's place in the "ignore" regular expression
}

// tplMasks: ORDER MATTERS (the more specific first). UUID and timestamp after numbers, IP after number, long hexadecimal after number.
var tplMasks = []tplMask{
	{typ: "UUID", re: `\b[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}\b`, cls: `[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`},
	{typ: "TS", re: `\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`, cls: `\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`},
	{typ: "BSDTS", re: `\b(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) +\d{1,2} \d{2}:\d{2}:\d{2}\b`, cls: `[A-Z][a-z]{2} +\d{1,2} \d{2}:\d{2}:\d{2}`},
	{typ: "IP", re: `\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`, cls: `\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}`},
	{typ: "TIME", re: `\b\d{2}:\d{2}:\d{2}(?:[.,]\d+)?\b`, cls: `\d{2}:\d{2}:\d{2}(?:[.,]\d+)?`},
	// Quoted value: escaped quotes inside it (\" - JSON inside JSON, SQL text) do not split the value.
	{typ: "STR", re: `([=:]\s*)"(?:[^"\\]|\\.)*"`, pre: true, wrap: `"`, cls: `(?:[^"\\]|\\.)*`},
	{typ: "SSTR", re: `([=:]\s*)'(?:[^'\\]|\\.)*'`, pre: true, wrap: `'`, cls: `(?:[^'\\]|\\.)*`},
	{typ: "HEX", re: `\b0x[0-9A-Fa-f]+\b`, cls: `0x[0-9A-Fa-f]+`},
	{typ: "NUM", re: `\b\d+(?:\.\d+)?\b`, cls: `\d+(?:\.\d+)?`},
	// An id mixing a letter + at least 4 digits ("U001150", "REL2101"); names with 3 or fewer digits (QS104INST, db01) stay constant.
	{typ: "ID", re: `\b[A-Za-z_]*\d{4,}[A-Za-z0-9_]*\b`, cls: `[A-Za-z_]*\d{4,}[A-Za-z0-9_]*`},
	{typ: "LHEX", re: `\b[0-9A-Fa-f]{12,}\b`, cls: `[0-9A-Fa-f]{12,}`},
	// Unquoted value in a key=value line (LEEF/CEF/kv: "DBUser=qsqw_3|"): the value is the variable, the key goes into the pattern. Earlier markers (⟨...⟩)
	// do not stay inside the value: the class leaves them out.
	{typ: "VAL", re: `(=)[^\s|,;&"'=⟨⟩]+`, pre: true, cls: `[^\s|,;&"'=⟨⟩]+`},
}

// tplHeadRe: the syslog <PRI> and (in RFC 5424) "VERSION " prefix, which go into the pattern as they are. The version digit is a version only if a space follows:
// in the line "<134>2026-11-18T05:..." the "2" is the first digit of the year (lab: because of this the timestamp was not recognised and every minute became a separate pattern).
const tplHeadRe = `^<\d{1,3}>(?:\d )?`

var (
	tplMasksCompiled []*regexp.Regexp
	tplHeadCompiled  = regexp.MustCompile(tplHeadRe)
	tplMarkerRe      *regexp.Regexp
)

func init() {
	names := make([]string, 0, len(tplMasks))
	for _, m := range tplMasks {
		tplMasksCompiled = append(tplMasksCompiled, regexp.MustCompile(m.re))
		names = append(names, m.typ)
	}
	tplMarkerRe = regexp.MustCompile(`⟨(` + strings.Join(names, "|") + `)⟩`)
}

func tplMarker(typ string) string { return "⟨" + typ + "⟩" }

// maskLineTemplate: the typed pattern of a line (gives the same result as the ClickHouse expression).
func maskLineTemplate(line string) string {
	head := tplHeadCompiled.FindString(line)
	tail := line[len(head):]
	for i, m := range tplMasks {
		repl := m.wrap + tplMarker(m.typ) + m.wrap
		if m.pre {
			repl = "${1}" + repl
		}
		tail = tplMasksCompiled[i].ReplaceAllString(tail, repl)
	}
	return head + tail
}

// templateDisplay: the pattern shown to the user (every marker is "*").
func templateDisplay(typed string) string { return tplMarkerRe.ReplaceAllString(typed, "*") }

// templateParts: the constant and variable parts of the pattern (the UI highlights the variables).
type templatePart struct {
	Text string `json:"text,omitempty"`
	Var  string `json:"var,omitempty"` // the type of the variable (NUM, IP ...)
}

func templatePartsOf(typed string) []templatePart {
	var out []templatePart
	last := 0
	for _, loc := range tplMarkerRe.FindAllStringSubmatchIndex(typed, -1) {
		if loc[0] > last {
			out = append(out, templatePart{Text: typed[last:loc[0]]})
		}
		out = append(out, templatePart{Var: typed[loc[2]:loc[3]]})
		last = loc[1]
	}
	if last < len(typed) {
		out = append(out, templatePart{Text: typed[last:]})
	}
	return out
}

func tplClass(typ string) string {
	for _, m := range tplMasks {
		if m.typ == typ {
			return m.cls
		}
	}
	return `.+?`
}

// unparsedTemplateRegex: a regular expression, anchored with ^...$, that matches the pattern exactly (only the variables free).
func unparsedTemplateRegex(typed string) string {
	var b strings.Builder
	b.WriteString("^")
	for _, p := range templatePartsOf(typed) {
		if p.Var != "" {
			b.WriteString(tplClass(p.Var))
		} else {
			b.WriteString(regexp.QuoteMeta(p.Text))
		}
	}
	b.WriteString("$")
	return b.String()
}

// unparsedTemplateExpr: the typed pattern of raw_payload (a ClickHouse expression; the same as maskLineTemplate).
func unparsedTemplateExpr(col string) string {
	head := fmt.Sprintf("extract(%s, %s)", col, chStr("("+tplHeadRe+")"))
	tail := fmt.Sprintf("substring(%s, length(%s) + 1)", col, head)
	for _, m := range tplMasks {
		repl := m.wrap + tplMarker(m.typ) + m.wrap
		if m.pre {
			repl = `\1` + repl
		}
		tail = fmt.Sprintf("replaceRegexpAll(%s, %s, %s)", tail, chStr(m.re), chStr(repl))
	}
	return fmt.Sprintf("concat(%s, %s)", head, tail)
}

// ---- gruplar ----

type unparsedGroup struct {
	Source      string         `json:"source"`
	Template    string         `json:"template"`       // shown on screen (with *)
	Typed       string         `json:"typed_template"` // with typed markers (the ignore / AI request comes with this)
	Parts       []templatePart `json:"parts"`
	Count       uint64         `json:"count"`
	FirstSeen   string         `json:"first_seen"`
	LastSeen    string         `json:"last_seen"`
	Sample      string         `json:"sample"`
	SampleLogID string         `json:"sample_log_id"`
	Samples     []string       `json:"samples"` // at most 5 different samples (for AI and the wizard)
	IgnoreRegex string         `json:"ignore_regex"`
	Score       float64        `json:"score"` // count x recency (ordering)
	Format      unparsedFormat `json:"format"`
	Noise       *noiseHint     `json:"noise,omitempty"`
	Explain     []Loc          `json:"explain,omitempty"` // why the variables were counted as variables
}

type unparsedFormat struct {
	Header string `json:"header"` // none | rfc5424 | rfc3164
	Body   string `json:"body"`   // json | kv | cef | leef | delimited | raw
	App    string `json:"app,omitempty"`
}

type noiseHint struct {
	Reason Loc `json:"reason"`
}

var (
	reRFC5424 = regexp.MustCompile(`^<\d{1,3}>1 \S+ \S+ (\S+) \S+ \S+ (?:-|(?:\[[^\]]*\])+) ?`)
	reRFC3164 = regexp.MustCompile(`^(?:<\d{1,3}>)?[A-Z][a-z]{2} +\d{1,2} \d{2}:\d{2}:\d{2} \S+ ([^:\[\s]+)(?:\[\d+\])?: ?`)
	reKVPair  = regexp.MustCompile(`(?:^|[\s|;,&\t])"?[A-Za-z_@][\w.@-]*"?=`)
	// Obvious noise: health check, probe/test traffic, heartbeat (only a SUGGESTION; nothing is ignored automatically).
	reNoise = regexp.MustCompile(`(?i)\b(health[ _-]?check|healthz|readyz|livez|heartbeat|keep-?alive|ping|probe|qs\w*probe|canary|smoke[ _-]?test|test)\b`)
)

// detectUnparsedFormat: the header (syslog 5424/3164) and body format (the same rules as the wizard's detection in the UI, in a coarse form).
func detectUnparsedFormat(line string) unparsedFormat {
	f := unparsedFormat{Header: "none", Body: "raw"}
	body := line
	if m := reRFC5424.FindStringSubmatch(line); m != nil {
		f.Header, body = "rfc5424", line[len(m[0]):]
		if m[1] != "-" {
			f.App = m[1]
		}
	} else if m := reRFC3164.FindStringSubmatch(line); m != nil {
		f.Header, body, f.App = "rfc3164", line[len(m[0]):], m[1]
	}
	b := strings.TrimSpace(body)
	switch {
	case strings.HasPrefix(b, "LEEF:"):
		f.Body = "leef"
	case strings.HasPrefix(b, "CEF:"):
		f.Body = "cef"
	case strings.HasPrefix(b, "{") && json.Valid([]byte(b)):
		f.Body = "json"
	case len(reKVPair.FindAllString(b, -1)) >= 2:
		f.Body = "kv"
	case strings.Count(b, "|") >= 3 || strings.Count(b, "\t") >= 3 || strings.Count(b, ";") >= 3 || strings.Count(b, ",") >= 3:
		f.Body = "delimited"
	}
	return f
}

// noiseHintFor: the obvious-noise marker (health check/probe/test/heartbeat) and its reason.
func noiseHintFor(typed string) *noiseHint {
	disp := templateDisplay(typed)
	m := reNoise.FindString(disp)
	if m == "" {
		return nil
	}
	return &noiseHint{Reason: L(
		fmt.Sprintf("“%s” sözcüğü sağlık denetimi, yoklama ya da deneme trafiğine benziyor: yok saymak için iyi bir aday (kendiliğinden yok sayılmaz).", m),
		fmt.Sprintf("The word “%s” looks like health-check, probe or test traffic: a good candidate to ignore (never ignored automatically).", m))}
}

// explainVariables: a short explanation for each variable type; numbers that increase like a counter (seq=*, id=*) are noted separately.
func explainVariables(typed string, samples []string) []Loc {
	var out []Loc
	seen := map[string]bool{}
	for _, p := range templatePartsOf(typed) {
		if p.Var == "" || seen[p.Var] {
			continue
		}
		seen[p.Var] = true
		switch p.Var {
		case "NUM":
			out = append(out, L("* (sayı): satırdan satıra değişen sayılar tek kalıpta toplandı.", "* (number): numbers that change from line to line are grouped into one shape."))
		case "IP":
			out = append(out, L("* (IP): IP adresleri değişken sayıldı.", "* (IP): IP addresses are treated as variable."))
		case "TS", "BSDTS", "TIME":
			out = append(out, L("* (zaman): zaman damgaları değişken sayıldı.", "* (time): timestamps are treated as variable."))
		case "UUID", "HEX", "LHEX", "ID":
			out = append(out, L("* (kimlik): UUID/onaltılık kimlikler değişken sayıldı.", "* (id): UUIDs/hex identifiers are treated as variable."))
		case "STR", "SSTR", "VAL":
			out = append(out, L("* (değer): = ya da : sonrası değerler değişken sayıldı; anahtar adları kalıba girer.", "* (value): values after = or : are treated as variable; the key names stay in the shape."))
		}
	}
	// Increasing counter: the pattern has "key=*" and in the samples that value increases in sequence.
	if k, ok := monotonicCounter(typed, samples); ok {
		out = append(out, L(fmt.Sprintf("%s=* sırayla artan bir sayaç: her satırda farklı, biçim aynı.", k), fmt.Sprintf("%s=* is a monotonically increasing counter: different on every line, same shape.", k)))
	}
	return out
}

var reKeyNum = regexp.MustCompile(`([A-Za-z_][\w.-]*)=⟨NUM⟩`)

func monotonicCounter(typed string, samples []string) (string, bool) {
	m := reKeyNum.FindStringSubmatch(typed)
	if m == nil || len(samples) < 3 {
		return "", false
	}
	re := regexp.MustCompile(regexp.QuoteMeta(m[1]) + `=(\d+)\b`)
	var vals []int64
	for _, s := range samples {
		if x := re.FindStringSubmatch(s); x != nil {
			if v, err := strconv.ParseInt(x[1], 10, 64); err == nil {
				vals = append(vals, v)
			}
		}
	}
	if len(vals) < 3 {
		return "", false
	}
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
	for i := 1; i < len(vals); i++ {
		if vals[i] == vals[i-1] {
			return "", false
		}
	}
	return m[1], true
}

// groupScore: count x recency (last seen within 1 hour ~ full weight; decreases as days pass).
func groupScore(count uint64, last time.Time, now time.Time) float64 {
	age := now.Sub(last).Hours()
	if age < 0 {
		age = 0
	}
	return float64(count) / (1 + age/6)
}

// UnparsedGroupsHandler: GET /api/v1/system/unparsed/groups?limit=100 -> the queue split into pattern groups.
func (pm *PolicyManager) UnparsedGroupsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET gerekli", "GET required"))
		return
	}
	limit := 100
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 500 {
		limit = v
	}
	if pm.Repo == nil || pm.Repo.Conn == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("ClickHouse bağlı değil", "ClickHouse is not connected"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	groups, total, ngroups, err := pm.unparsedGroups(ctx, limit)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("kuyruk okunamadı: "+err.Error(), "queue could not be read: "+err.Error()))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"total": total, "groups_total": ngroups, "groups": groups})
}

func (pm *PolicyManager) unparsedGroups(ctx context.Context, limit int) ([]unparsedGroup, uint64, uint64, error) {
	expr := unparsedTemplateExpr("raw_payload")
	// At most 5 different samples; ordering is count x recency (in Go; the 3xlimit groups with the largest count are read from ClickHouse).
	q := fmt.Sprintf(`SELECT source, tpl, c, toString(fs), toString(ls), toUnixTimestamp64Milli(ls), smp, sid, ng, tot FROM (
		SELECT source, %s AS tpl, count() AS c, min(event_time) AS fs, max(event_time) AS ls,
			groupUniqArray(5)(raw_payload) AS smp, toString(argMax(log_id, event_time)) AS sid,
			count() OVER () AS ng, sum(count()) OVER () AS tot
		FROM unparsed_logs_queue GROUP BY source, tpl) ORDER BY c DESC LIMIT {lim:UInt64}
		SETTINGS max_execution_time = 25`, expr)
	// Server-side query parameter ({name:Type} + clickhouse.Named): the patterns of the pattern expression contain "?" and "{2}:"; clickhouse-go in positional
	// binding takes a "?" inside quotes for a parameter, and when it sees "{n}:" it counts the query as server-parameterised.
	rows, err := pm.Repo.Conn.Query(ctx, q, clickhouse.Named("lim", uint64(limit*3)))
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	now := time.Now()
	var out []unparsedGroup
	var total, ngroups uint64
	for rows.Next() {
		var g unparsedGroup
		var lastMs int64
		var smp []string
		if err := rows.Scan(&g.Source, &g.Typed, &g.Count, &g.FirstSeen, &g.LastSeen, &lastMs, &smp, &g.SampleLogID, &ngroups, &total); err != nil {
			return nil, 0, 0, err
		}
		sort.Strings(smp)
		g.Samples = smp
		if len(smp) > 0 {
			g.Sample = smp[len(smp)-1]
		}
		g.Template = templateDisplay(g.Typed)
		g.Parts = templatePartsOf(g.Typed)
		g.IgnoreRegex = unparsedTemplateRegex(g.Typed)
		g.Score = math.Round(groupScore(g.Count, time.UnixMilli(lastMs), now)*100) / 100
		g.Format = detectUnparsedFormat(g.Sample)
		g.Noise = noiseHintFor(g.Typed)
		g.Explain = explainVariables(g.Typed, smp)
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, total, ngroups, nil
}

// groupMatchCount: the number of lines in a group whose pattern is typed and those that match re (ClickHouse; the pattern is a bound parameter).
func (pm *PolicyManager) groupMatchCount(ctx context.Context, typed, re2 string) (total, matched uint64, err error) {
	// The pattern and the template go as SQL text literals (chStr: backslash, quote and newline are escaped). A server-side parameter
	// ({x:String}) is not used: ClickHouse turns the \" sequence into a quote in a parameter value, the pattern of JSON lines and the pattern changed and the group
	// count came out 0 (lab, Nov 19; TestUnparsedGroupsClickHouseMatchesGo).
	expr := unparsedTemplateExpr("raw_payload")
	err = pm.Repo.Conn.QueryRow(ctx, fmt.Sprintf(`SELECT count(), countIf(match(raw_payload, %s)) FROM unparsed_logs_queue WHERE %s = %s SETTINGS max_execution_time = 25`,
		chStr(re2), expr, chStr(typed))).Scan(&total, &matched)
	return
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/humantime"
)

// The query side of the Q&A assistant. Name matching, operation classes, dictionary and execution come from the "Ask" trial of 2.0.24-2.0.26
// (there was a rule-based parser there; now the language model extracts the query plan: assistant_plan.go). The model does not write SQL:
// this code builds the filters and the SQL, names are matched with the names in the real data, a name that is not found is not silently ignored.

// askFilter is a filter extracted from the question.
type askFilter struct {
	Key   string `json:"key"`  // to remove it (ignore=key)
	Kind  string `json:"kind"` // user | time | op | sql | status | object | database | server | client | engine
	Label Loc    `json:"label"`
	Value string `json:"value"`
	cond  string
	args  []any
	// tplCond/tplArgs: the same filter on the patterns of the analysis summary (verb, sql_query); if empty cond is used.
	tplCond string
	tplArgs []any
	// factsCond/factsArgs: the filter's counterpart in the dashboard summary (dash_facts_hourly) (kept wide); for archive/hot day pruning.
	factsCond string
	factsArgs []any
	// factsExact/factsExactArgs: the EXACT counterpart in the facts table (not a superset): the answer may count the facts rows of exactly proven days with it
	// (operation filter: the command class of the facts row, plus the verb pattern when only part of a class is asked). Empty: no exact counterpart.
	// opVerbRE: the verb pattern of a partial-class operation filter (the facts hold the STORED verb, see assistantOpVerbsSafe); empty for whole classes.
	factsExact     string
	factsExactArgs []any
	opVerbRE       string
	// from/to: the range of the time filter (to see whether it extends into the cold tier).
	from, to time.Time
	// auto: the default "last 1 year" window added when there is no time in the question (askEnsureWindow). It starts at a UTC day start: the dashboard summaries
	// (hourly/daily) can count this window exactly, the summary fast path (assistant_summary.go) accepts only this window.
	auto bool
}

// askUnknown is a name that is in the question but could not be found in the data.
type askUnknown struct {
	Kind        string   `json:"kind"`
	Text        string   `json:"text"`
	Suggestions []string `json:"suggestions"`
}

type askPlan struct {
	Filters []askFilter  `json:"filters"`
	Unknown []askUnknown `json:"unknown"`
	// NoData: there is no activity at all in the store (a new installation); the answer says "no data yet", does not suggest a 1970-dated "nearest" range.
	NoData bool `json:"no_data,omitempty"`
	// GroupBy: the plan's grouping dimension ("most ...", "from a single client ..."); server-internal only (for the uncovered-constraint check).
	GroupBy string `json:"-"`
}

// askVocab is the real values the names in the question are matched with.
type askVocab struct {
	Users, Objects, Databases, Servers, Clients, Hosts []string
	MinTime, MaxTime                                   time.Time
}

// normalizeVocabTimes: on an empty table ClickHouse min/max returns a zero timestamp (1970-01-01); this means "no data" (zero time).
// Otherwise on an empty installation the question was answered as "closest: 1970-01-01 - 1970-01-01" (2.0.98 image E2E).
func normalizeVocabTimes(v *askVocab) {
	if v.MaxTime.Year() < 1971 {
		v.MinTime, v.MaxTime = time.Time{}, time.Time{}
		return
	}
	if v.MinTime.Year() < 1971 {
		v.MinTime = time.Time{}
	}
}

// ---- text helpers ----

var askFoldRepl = strings.NewReplacer("İ", "i", "I", "i", "ı", "i", "Ş", "s", "ş", "s", "Ğ", "g", "ğ", "g", "Ü", "u", "ü", "u", "Ö", "o", "ö", "o", "Ç", "c", "ç", "c", "’", "'")

// askFold reduces Turkish letters to ASCII and lowercases ("SEMİH'in" -> "semih'in").
func askFold(s string) string { return strings.ToLower(askFoldRepl.Replace(s)) }

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}

// askSuggest is the values closest to a name that was not found (at most 5).
func askSuggest(name string, vocab []string) []string {
	type cand struct {
		v string
		d int
	}
	f := askFold(name)
	var cs []cand
	for _, v := range vocab {
		k := askNameKeys(v)
		best := 99
		for _, key := range k {
			d := levenshtein(f, key)
			if strings.Contains(key, f) || strings.Contains(f, key) {
				d = min(d, 1)
			}
			best = min(best, d)
		}
		if best <= max(2, len([]rune(f))/3) {
			cs = append(cs, cand{v, best})
		}
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].d < cs[j].d || cs[i].d == cs[j].d && cs[i].v < cs[j].v })
	out := []string{}
	for i := 0; i < len(cs) && i < 5; i++ {
		out = append(out, cs[i].v)
	}
	return out
}

// askNameKeys is the match keys of a name: the whole, the "name" part of "DOMAIN\name", the "NAME" part of "NAME (OS USER)" (folded).
func askNameKeys(v string) []string {
	f := askFold(strings.TrimSpace(v))
	keys := []string{f}
	if i := strings.LastIndex(f, `\`); i >= 0 && i+1 < len(f) {
		keys = append(keys, f[i+1:])
	}
	if i := strings.Index(f, " ("); i > 0 {
		keys = append(keys, f[:i])
		if j := strings.LastIndex(f[:i], `\`); j >= 0 {
			keys = append(keys, f[j+1:i])
		}
	}
	return keys
}

// ---- zaman ----

type askOpClass struct {
	key   string
	label Loc
	verbs []string
	words []string // folded keywords (may take a suffix)
}

var askOpClasses = []askOpClass{
	{"dml", L("DML (INSERT, UPDATE, DELETE, MERGE)", "DML (INSERT, UPDATE, DELETE, MERGE)"), []string{"INSERT", "UPDATE", "DELETE", "MERGE", "UPSERT", "REPLACE"}, []string{"dml"}},
	{"ddl", L("DDL (CREATE, ALTER, DROP, TRUNCATE, RENAME)", "DDL (CREATE, ALTER, DROP, TRUNCATE, RENAME)"), []string{"CREATE", "ALTER", "DROP", "TRUNCATE", "RENAME"}, []string{"ddl"}},
	{"dcl", L("DCL / yetki (GRANT, REVOKE)", "DCL / privileges (GRANT, REVOKE)"), []string{"GRANT", "REVOKE", "DENY"}, []string{"dcl", "yetkilendirme"}},
	{"select", L("Okuma (SELECT)", "Reads (SELECT)"), []string{"SELECT", "WITH"}, []string{"select", "okuma", "okuyan", "okudugu", "okunan", "reads", "read"}},
	{"delete", L("Silme (DELETE)", "Deletes (DELETE)"), []string{"DELETE"}, []string{"delete", "silme", "sildigi", "silinen", "silen", "silmis", "deletes"}},
	{"update", L("Güncelleme (UPDATE)", "Updates (UPDATE)"), []string{"UPDATE"}, []string{"update", "updates", "guncelleme", "guncelledigi", "guncellenen", "guncelleyen"}},
	{"insert", L("Ekleme (INSERT)", "Inserts (INSERT)"), []string{"INSERT"}, []string{"insert", "inserts", "ekleme", "ekledigi", "eklenen", "ekleyen"}},
	{"drop", L("DROP", "DROP"), []string{"DROP"}, []string{"drop"}},
	{"truncate", L("TRUNCATE", "TRUNCATE"), []string{"TRUNCATE"}, []string{"truncate"}},
	{"create", L("CREATE", "CREATE"), []string{"CREATE"}, []string{"create"}},
	{"alter", L("ALTER", "ALTER"), []string{"ALTER"}, []string{"alter"}},
	{"grant", L("GRANT", "GRANT"), []string{"GRANT"}, []string{"grant"}},
	{"revoke", L("REVOKE", "REVOKE"), []string{"REVOKE"}, []string{"revoke"}},
	{"exec", L("Prosedür çalıştırma (EXEC)", "Procedure calls (EXEC)"), []string{"EXEC", "EXECUTE", "CALL"}, []string{"exec", "execute", "prosedur", "procedure"}},
}

// askFirstKeywordRE is the first keyword of the SQL (a sp_executesql / EXEC wrapper is skipped). It goes to ClickHouse as a parameter.
const askFirstKeywordRE = `^\s*(?:EXEC(?:UTE)?\s+)?(?:SP_EXECUTESQL\s+N?'?\s*)?([A-Z_]+)`

// questionUsers: if the model gave no user, words written in capitals in the question ("SA", "ROOT") or immediately before the word "user/kullanıcı"
// that match a user name in the data exactly (a Turkish suffix is dropped: "ROOT'un"). 2.0.53 lab: the plan of "when did SA last log in?"
// had no user; the answer gave the last event of all SQL Server events.
func questionUsers(q string, vocab []string) []string {
	known := map[string]string{}
	for _, u := range vocab {
		// also the short form of "DOMAIN\name" / "name (description)" ("ahmet" names CORP\AHMET): askNameKeys, exact keys only
		for _, k := range askNameKeys(u) {
			if _, dup := known[k]; !dup {
				known[k] = u
			}
		}
		known[askFold(u)] = u
	}
	toks := askUserTokRe.FindAllString(q, -1)
	var out []string
	for i, t := range toks {
		base := askTokenBase(t)
		if base == "" {
			continue // a word consisting only of apostrophes (2.0.138 D2)
		}
		next := ""
		if i+1 < len(toks) {
			next = askFold(toks[i+1])
		}
		upper := len(base) >= 2 && base == strings.ToUpper(base) && strings.ToUpper(base) != strings.ToLower(base) &&
			askVerbClass[base] == "" && !askNotUserWords[base]
		named := strings.HasPrefix(next, "kullanici") || strings.HasPrefix(next, "user") || strings.HasPrefix(next, "hesab")
		// A name written in lower case too (4+ letters, if not an ordinary word/month/SQL verb): "what did alexadmin do in 2024?" (2.0.54 lab).
		plain := len([]rune(base)) >= 4 && !askCommonWords[askFold(base)] && askVerbClass[strings.ToUpper(base)] == "" && askMonths[askFold(base)] == 0
		// An engine name ("couchbase events"; may be the same as a user name in the data) is a user only if followed by "user".
		if askIsEngineWord(base) {
			upper, plain = false, false
		}
		if u, ok := known[askFold(base)]; ok && (upper || named || plain) && !containsStr(out, u) {
			out = append(out, u)
		}
	}
	return out
}

// questionHosts: an IP address written in the question but not in the plan (2.0.54 lab: the plan of "how many events came from client 192.0.2.134 ..." had no client;
// the answer counted all events). It is assigned according to where it is in the data (only in server or only in client addresses); if it is in both places or
// in neither, by the word next to it (client/source/from <-> server/target/on); if it cannot be decided it is not added.
func questionHosts(p *assistantPlan, q string, v askVocab) {
	f := askFold(q)
	for _, m := range askIPv4Re.FindAllStringIndex(f, -1) {
		ip := f[m[0]:m[1]]
		if net.ParseIP(ip) == nil || containsStr(p.Servers, ip) || containsStr(p.Clients, ip) {
			continue
		}
		isServer, isClient := containsStr(v.Servers, ip), containsStr(v.Clients, ip)
		if isServer == isClient {
			near := f[max(0, m[0]-30):min(len(f), m[1]+30)]
			isServer, isClient = askServerWordRe.MatchString(near), askClientWordRe.MatchString(near)
		}
		switch {
		case isServer && !isClient:
			p.Servers = append(p.Servers, ip)
		case isClient && !isServer:
			p.Clients = append(p.Clients, ip)
		}
	}
}

var (
	askIPv4Re       = regexp.MustCompile(`\b[0-9]{1,3}(?:\.[0-9]{1,3}){3}\b`)
	askServerWordRe = regexp.MustCompile(`\b(sunucu\w*|server\w*|hedef\w*|instance\w*)\b`)
	askClientWordRe = regexp.MustCompile(`\b(istemci\w*|client\w*|kaynak\w*|from)\b`)
)

// askIsEngineWord: whether the word is the name of a database engine (askEngineRE).
func askIsEngineWord(w string) bool {
	for _, re := range askEngineRE {
		if m := regexp.MustCompile(`^(?:` + strings.TrimPrefix(re, "(?i)") + `)$`); m.MatchString(strings.ToLower(w)) {
			return true
		}
	}
	return false
}

// askCommonWords: ordinary words that are not counted as a user name when written in lower case (folded).
var askCommonWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`what when which where whom whose with from most many much show list last first were there have does done that this these those
		into over users user tables table queries query server servers client clients database databases program programs events event
		count total time times command commands statement statements failed error errors access accessed admin system test guest
		kullanici kullanicilar tablo tablolar sorgu sorgular sunucu sunucular istemci istemciler veritabani olay olaylar komut komutlar
		hangi hangileri neler nedir kadar zaman once sonra gecen bugun hata basarisiz yapan yapmis yapilan erisen erisilen calisan calistiran`) {
		askCommonWords[w] = true
	}
}

// askNotUserWords: words written in capitals but not counted as a user name (verbs from askVerbClass).
var askNotUserWords = map[string]bool{"DML": true, "DDL": true, "DCL": true, "SQL": true, "IP": true, "DB": true, "TABLE": true, "DATABASE": true}

var askUserTokRe = regexp.MustCompile(`[\p{L}0-9_@.\\$#'’-]+`)

// askOpConds: the operation type filter is the same definition as the report "Open in report" opens (assistant_report.go): if the whole class was asked the command class
// (commandClassExpr; the report's command_class parameter), if only part of the class was asked also the first word of the effective verb (the report's verb
// parameter). 2.0.53 lab: the answer to "DDL commands on server 192.0.2.171 in March 2026" also counted the CREATE TABLEs inside sp_executesql
// (863), the report left them in the EXEC class (858). cond is for the raw table (effective verb), tpl for the analysis summary patterns (verb).
// For verbs of unknown class the old condition (askOpCond).
func askOpConds(verbs []string) (cond string, args []any, tpl string, tplArgs []any) {
	classes := askOpClassesOf(verbs)
	if len(classes) == 0 {
		c, a := askOpCond(verbs)
		return c, a, c, a
	}
	partial := askOpPartial(verbs, classes)
	// effective: the effective verb for the raw table (including restore mapping); the plain verb column for the pattern summary (the restore columns are not there).
	build := func(verb string, effective bool) (string, []any) {
		pf, pa := commandClassPrefilterFor(verb, classes, effective)
		c := commandClassExprWith(verb) + " IN ?"
		a := []any{classes}
		if pf != "" {
			c, a = pf+" AND "+c, append(pa, a...)
		}
		if partial {
			pf, pa := "multiSearchAnyCaseInsensitive(toString("+verb+"), ?)", []any{uniqStrings(verbs)}
			if effective {
				pf, pa = effectiveVerbMayContain(uniqStrings(verbs))
			}
			c, a = pf+" AND "+c+" AND match(toString("+verb+"), ?)", append(append(pa, a...), `(?i)^(`+reAlt(uniqStrings(verbs))+`)\b`)
		}
		return "(" + c + ")", a
	}
	cond, args = build(guardiumEffectiveVerbExpr, true)
	tpl, tplArgs = build("verb", false)
	return cond, args, tpl, tplArgs
}

// askOpPartial: only part of the (single) command class is asked (INSERT of DML, GRANT of DCL): the verb is matched besides the class.
func askOpPartial(verbs, classes []string) bool {
	if len(classes) != 1 {
		return false
	}
	for v := range askClassVerbs(classes[0]) {
		if !containsStr(verbs, v) {
			return true
		}
	}
	return false
}

// askOpFactsExact: the operation filter in the facts table (dash_facts_hourly), exact and not a superset: cls is the command class of the effective verb
// (computed by the rollup with the same expression as the report's command_class), verb the stored verb. Partial class: the verb pattern of the report's
// verb filter on the stored verb; re is returned for the stored-verb guard. ok=false: the verbs have no class (askOpCond fallback), the facts cannot answer.
func askOpFactsExact(verbs []string) (cond string, args []any, re string, ok bool) {
	classes := askOpClassesOf(verbs)
	if len(classes) == 0 {
		return "", nil, "", false
	}
	cond, args = "toString(cls) IN ?", []any{classes}
	if askOpPartial(verbs, classes) {
		re = `(?i)^(` + reAlt(uniqStrings(verbs)) + `)\b`
		cond, args = cond+" AND match(toString(verb), ?)", append(args, re)
	}
	return cond, args, re, true
}

// askOpClassesOf: the command classes of the verbs (ordered, unique).
func askOpClassesOf(verbs []string) []string {
	seen := map[string]bool{}
	var classes []string
	for _, v := range verbs {
		if c := askVerbClass[v]; c != "" && !seen[c] {
			seen[c] = true
			classes = append(classes, c)
		}
	}
	sort.Strings(classes)
	return classes
}

// askOpFactsCond: the counterpart of the operation type filter in the dashboard summary (the summary's cls is the command class). Used only in
// answers that count SQL executions (askSQLEventsCond): the summary's cls is empty on non-SQL rows. Since the report's pruning also keeps non-SQL rows as candidates it
// matches every day; the answer reads no non-SQL rows (2.0.62 lab: with the "OR non-SQL" condition all 492 archive days were read).
func askOpFactsCond(verbs []string) (string, []any) {
	classes := askOpClassesOf(verbs)
	if len(classes) == 0 {
		return "", nil
	}
	return "toString(cls) IN ?", []any{classes}
}

// askOpCond: the verb column or the first keyword of the SQL. A regular expression is expensive: first a cheap substring search (multiSearchAny) eliminates the row,
// the expression runs only on candidate rows (in the lab 31 s -> 10 s on 20 million rows of one year).
func askOpCond(verbs []string) (string, []any) {
	return "(upper(verb) IN ? OR (multiSearchAnyCaseInsensitive(substring(sql_query, 1, 300), ?) AND extract(upperUTF8(substring(sql_query, 1, 300)), ?) IN ?))",
		[]any{verbs, verbs, askFirstKeywordRE, verbs}
}

var askEngines = map[string]string{
	"oracle": "ORACLE", "mssql": "SQLSERVER", "sqlserver": "SQLSERVER", "postgres": "POSTGRESQL", "postgresql": "POSTGRESQL", "mysql": "MYSQL", "mariadb": "MYSQL",
	"mongo": "MONGODB", "mongodb": "MONGODB", "couchbase": "COUCHBASE", "db2": "DB2", "hana": "HANA",
}

func uniqStrings(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ---- dictionary (ClickHouse; 10 min cache) ----

type askVocabCache struct {
	mu      sync.Mutex
	v       askVocab
	at      time.Time
	loading bool
}

func (s *AssistantService) vocab(ctx context.Context) (askVocab, error) {
	s.vocabCache.mu.Lock()
	have, age := !s.vocabCache.at.IsZero(), time.Since(s.vocabCache.at)
	v := s.vocabCache.v
	if have && age >= 10*time.Minute && !s.vocabCache.loading {
		// A stale dictionary is used immediately, the new one is read in the background (so a full table scan does not hold up the question).
		s.vocabCache.loading = true
		go func() {
			nv, err := s.loadVocab(context.Background())
			s.vocabCache.mu.Lock()
			if err == nil {
				s.vocabCache.v, s.vocabCache.at = nv, time.Now()
			}
			s.vocabCache.loading = false
			s.vocabCache.mu.Unlock()
		}()
	}
	s.vocabCache.mu.Unlock()
	if have {
		return v, nil
	}
	nv, err := s.loadVocab(ctx)
	if err != nil {
		return nv, err
	}
	s.vocabCache.mu.Lock()
	s.vocabCache.v, s.vocabCache.at = nv, time.Now()
	s.vocabCache.mu.Unlock()
	return nv, nil
}

// warmVocab reads the dictionary in advance in the background (when the tab opens; so the first question does not wait).
func (s *AssistantService) warmVocab() {
	s.vocabCache.mu.Lock()
	if !s.vocabCache.at.IsZero() || s.vocabCache.loading || s.chErr() != nil {
		s.vocabCache.mu.Unlock()
		return
	}
	s.vocabCache.loading = true
	s.vocabCache.mu.Unlock()
	go func() {
		nv, err := s.loadVocab(context.Background())
		s.vocabCache.mu.Lock()
		if err == nil {
			s.vocabCache.v, s.vocabCache.at = nv, time.Now()
		}
		s.vocabCache.loading = false
		s.vocabCache.mu.Unlock()
	}()
}

func (s *AssistantService) loadVocab(ctx context.Context) (askVocab, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	conn := s.a.GM.Repo.Conn
	var v askVocab
	err := conn.QueryRow(ctx, `SELECT
			arrayFilter(x -> x != '', groupUniqArray(2000)(db_user)),
			arrayFilter(x -> x != '', groupUniqArray(500)(db_name)),
			arrayFilter(x -> x != '', groupUniqArray(500)(server_ip)),
			arrayFilter(x -> x != '', groupUniqArray(2000)(client_ip)),
			arrayFilter(x -> x != '' AND x != 'N/A', groupUniqArray(500)(server_hostname)),
			min(sql_timestamp), max(sql_timestamp)
		FROM global_db_activity_logs SETTINGS max_execution_time = 170`).Scan(&v.Users, &v.Databases, &v.Servers, &v.Clients, &v.Hosts, &v.MinTime, &v.MaxTime)
	if err != nil {
		return v, err
	}
	// The dashboard summary table keeps all time (including months deleted from the hot tier and moved to the locked archive): user, client, database
	// names and the real start of the data are read from here too; so a user that remains only in the archive is not counted as "not found".
	var ru, rc, rd []string
	var rmin, rmax time.Time
	if err := conn.QueryRow(ctx, `SELECT arrayFilter(x -> x != '', groupUniqArray(5000)(db_user)), arrayFilter(x -> x != '', groupUniqArray(5000)(client_ip)),
			arrayFilter(x -> x != '', groupUniqArray(1000)(db_name)), min(hour), max(hour) FROM dash_facts_hourly SETTINGS max_execution_time = 60`).Scan(&ru, &rc, &rd, &rmin, &rmax); err == nil {
		v.Users, v.Clients, v.Databases = uniqStrings(append(v.Users, ru...)), uniqStrings(append(v.Clients, rc...)), uniqStrings(append(v.Databases, rd...))
		if !rmin.IsZero() && rmin.Year() > 1971 && (v.MinTime.IsZero() || v.MinTime.Year() < 1971 || rmin.Before(v.MinTime)) {
			v.MinTime = rmin
		}
		if rmax.After(v.MaxTime) {
			v.MaxTime = rmax.Add(time.Hour)
		}
	}
	normalizeVocabTimes(&v)
	rows, err := conn.Query(ctx, `SELECT o FROM (SELECT arrayJoin(arrayMap(x -> trimBoth(x), splitByChar(',', objects))) AS o FROM global_db_activity_logs WHERE objects != '')
		WHERE o != '' AND length(o) <= 128 GROUP BY o ORDER BY count() DESC LIMIT 5000 SETTINGS max_execution_time = 170`)
	if err == nil {
		for rows.Next() {
			var o string
			if rows.Scan(&o) == nil {
				v.Objects = append(v.Objects, o)
			}
		}
		rows.Close()
	}
	return v, nil
}

// AskEvent is the result event.
type AskEvent struct {
	Time        time.Time `json:"time"`
	User        string    `json:"user"`
	ClientIP    string    `json:"client_ip"`
	Asset       string    `json:"asset"`
	Engine      string    `json:"engine"`
	Database    string    `json:"database"`
	Verb        string    `json:"verb"`
	RequestType string    `json:"request_type"`
	SQL         string    `json:"sql"`
}

type askBucket struct {
	Key   string `json:"key"`
	Count uint64 `json:"count"`
}

type askResult struct {
	// queryPhase: the plan is made and the data query is running (or ran): an error from here on is the database's, not the model's (askQueryFailed).
	queryPhase bool
	Query      string   `json:"query"`
	Plan       askPlan  `json:"plan"`
	Ignored    []string `json:"ignored"`
	// Answer is the single-sentence summary of the result (written with a template; the model produces no answer text).
	Answer Loc `json:"answer"`
	// Intent is the answer form the model extracted from the question (list | count | first | last | when).
	Intent string `json:"intent"`
	// FollowUp: the new message continued the earlier question of the conversation; what was kept from its plan and what the message changed (assistant_followup_merge.go). Nil for a question that stands alone.
	FollowUp *AskFollowUpInfo `json:"follow_up,omitempty"`
	// LLMPlan is the model's raw query plan (for transparency; filters are built from this and real names).
	LLMPlan *assistantPlan `json:"llm_plan,omitempty"`
	LLMMS   int64          `json:"llm_ms"`
	// PlanCheck: which path the plan took (model | repaired | rejected | rule), what was repaired, whether the model was asked again (2.0.140, F5).
	// "rejected": no reliable query could be built; the answer says so and total is not a count (no number for a different question).
	PlanCheck *AskPlanCheck `json:"plan_check,omitempty"`
	// LLM: which model made the plan (the enabled large model or the local model; if the large model could not be used, the reason).
	LLM      *llmUse     `json:"llm,omitempty"`
	Total    uint64      `json:"total"`
	ByVerb   []askBucket `json:"by_verb"`
	ByUser   []askBucket `json:"by_user"`
	ByPeriod []askBucket `json:"by_period"`
	Period   string      `json:"period"` // day | month
	Events   []AskEvent  `json:"events"`
	TimeZone string      `json:"time_zone"`
	TookMS   int64       `json:"took_ms"`
	Warning  *Loc        `json:"warning,omitempty"`
	// Archive: the search also read events in the locked archive (cold tier).
	Archive bool `json:"archive"`
	// First: the oldest matching event (only in "first / when" questions; the event list starts from the newest).
	First *AskEvent `json:"first,omitempty"`
	// GroupBy / ByGroup: in "most ..." questions the grouping dimension and the first 10 values that produce the most events.
	GroupBy string      `json:"group_by,omitempty"`
	ByGroup []askBucket `json:"by_group,omitempty"`
	// GroupCount: the number of distinct groups in a grouped answer (the number of rows the report's count mode will show; ByGroup is only the first 10). GroupCountCapped: the count
	// exceeded askGroupCountCap ("5000+" is shown).
	GroupCount       int  `json:"group_count,omitempty"`
	GroupCountCapped bool `json:"group_count_capped,omitempty"`
	// Summary: the total and first/last time were read from the analysis summary (no scan); the event list is from the last activity day.
	Summary bool `json:"summary"`
	// Report: the ready report to run for all the events and its parameters (assistant_report.go).
	Report *AskReport `json:"report,omitempty"`
	// Unsupported: concepts that are in the question but the engine could not build as a filter (assistant_unsupported.go); the report is prepared without them (2.0.119).
	Unsupported []askNote `json:"unsupported,omitempty"`
	// Hints: the limits of the applied concepts that should be known (business hours definition, sensitive scope, row count sources, dormant definition...; 2.0.119).
	Hints []askNote `json:"hints,omitempty"`
	// conceptNotes: those that could not be applied when building concepts (with the reason text); enters with a text specific to Unsupported.
	conceptNotes []askNote
	// WhereText: the conditions the plan applied to the activity record, as readable text (display only; 2.0.119).
	WhereText string `json:"where_text,omitempty"`
	// RuleBased: no model answered; the plan was extracted only from the question rules (if the request gave rule_fallback; 2.0.119).
	RuleBased bool `json:"rule_based,omitempty"`
	// RuleRequested: the rule-based result was given because the user said "show the rule-based result now" (the model was not unresponsive; 2.0.125).
	RuleRequested bool `json:"rule_requested,omitempty"`
	// Older*: there is no result in the default "last 1 year" window but there is older data (2.0.99, user decision): the answer asks "Shall I look
	// further back?"; the UI shows the suggested range (changeable), if confirmed the same question is asked again with explicit from/to.
	// OlderHint is for MCP/AI tools (to the model: ask the user, if they want call again with an explicit range).
	OlderAvailable bool       `json:"older_available,omitempty"`
	OlderFrom      *time.Time `json:"older_from,omitempty"`
	OlderTo        *time.Time `json:"older_to,omitempty"`
	OlderHint      string     `json:"older_hint,omitempty"`
	// repFrom/repTo: the report's time range (the first/last event known from the summary or the time filter; if empty all history).
	repFrom, repTo time.Time
	// factsDays: the number of whole days whose total is read from the dashboard summary (0: all raw read).
	factsDays int
}

// askGroupExprs: the expression grouped in "most" questions (the object column is a comma-separated list: each object is counted separately). The same expressions as the report's count mode
// (report_aggregate.go: aggDims) and the dashboard summary (objectsListExpr): "Open in report" shows the same counts.
var askGroupExprs = map[string]string{
	"user":      "if(toString(db_user) = '', '—', toString(db_user))",
	"database":  "toString(db_name)",
	"object":    "arrayJoin(" + objectsListExpr + ")",
	"server":    assetExpr,
	"client":    db.ClientKeySQL("client_ip"), // the same key as report_aggregate.go aggDims
	"program":   "if(toString(source_program) != '', toString(source_program), toString(program))",
	"operation": "if(verb = '', toString(request_type), upper(verb))",
}

// askSQLEventsCond: the rows Q&A counts: SQL executions. Policy violation rows are the Guardium alarm record of the same command; when counted together
// the command was counted twice (2.0.37 lab: "last GRANT" said 98, the DCL report showed 57 = 57 executions + 3 errors + 38 violations). The count
// is the same definition as the report opened with "Open in report" (sqlOnly; "failed" = Failed SQL Commands).
const askSQLEventsCond = `request_type IN ('DB_SQL','DB_ACCESS')`

// askBaseCond: if policy violations were asked, violation rows are counted (the filter type decides itself), otherwise SQL executions.
func askBaseCond(plan askPlan, ignore map[string]bool) string {
	for _, f := range plan.Filters {
		// "sequence": login attempts are not SQL executions (the filter limits the rows itself).
		if (f.Key == "violation" || f.Key == "sequence" || f.Key == "loginfailed") && !ignore[f.Key] {
			return ""
		}
	}
	return askSQLEventsCond
}

func (s *AssistantService) ask(ctx context.Context, q string, ignore map[string]bool, limit int) (askResult, error) {
	res, err := s.askInner(ctx, q, ignore, limit)
	if err != nil && res.queryPhase {
		err = askQueryFailed(ctx, err)
	}
	refused := err == nil && res.PlanCheck != nil && res.PlanCheck.Path == "rejected"
	if err == nil && res.PlanCheck != nil && res.PlanCheck.Path != "model" && res.PlanCheck.Path != "rule" {
		// Audit trail (no question text: it can name people): which path, what kinds were repaired.
		var kinds []string
		for _, r := range res.PlanCheck.Repairs {
			kinds = append(kinds, r.Kind+":"+r.Action)
		}
		log.Printf("[assistant] plan check: path=%s repairs=%v reasked=%v problems=%v", res.PlanCheck.Path, kinds, res.PlanCheck.Reasked, res.PlanCheck.Problems)
	}
	if err == nil && res.Total == 0 && !refused {
		s.offerOlder(ctx, &res)
	}
	if err == nil && !refused && !res.OlderAvailable {
		// The answer names the filters it was computed with, so a mismatch with the question is visible (2.0.140, F5).
		if ap := appliedFilters(res.Plan, ignore); ap.TR != "" {
			res.Answer = Loc{TR: res.Answer.TR + ap.TR, EN: res.Answer.EN + ap.EN}
		}
	}
	if err == nil && res.LLMPlan != nil {
		from, to := res.repFrom, res.repTo
		if from.IsZero() {
			from = askReportAllFrom()
		}
		if to.IsZero() || !to.After(from) {
			to = time.Now().Add(time.Minute)
		}
		res.Report = askReportFor(res.Plan, ignore, res.GroupBy, from, to)
	}
	if err == nil {
		res.Unsupported = askUnsupportedNotes(q, res.Plan, res.conceptNotes)
		res.WhereText = askWhereText(res.Plan, ignore)
	}
	return res, err
}

// offerOlder: if there are no events at all in the default "last 1 year" window (the automatic time filter) and there is data older than the window, it suggests
// looking further back (2.0.99). The start of the old data is read cheaply: if the question has a user, the first hour in the hourly dashboard summary of those users
// (dash_facts_hourly), otherwise the oldest time in the data dictionary; the raw table is not scanned. The suggested range is [start of the first day, window start - 1 s]:
// it does not overlap the window, is aligned to the hour boundary (a user question with an explicit range can be answered from the dashboard summary).
func (s *AssistantService) offerOlder(ctx context.Context, res *askResult) {
	var win askFilter
	found := false
	var users []string
	var others []askFilter // filters other than time and user (operation, SQL text, object, ...)
	for _, f := range res.Plan.Filters {
		if containsStr(res.Ignored, f.Key) {
			continue
		}
		switch {
		case f.Key == "time" && f.auto:
			win, found = f, true
		case f.Key == "time":
		case f.Key == "user" && len(f.args) == 1:
			if u, ok := f.args[0].([]string); ok {
				users = u
			}
		default:
			others = append(others, f)
		}
	}
	if !found || win.from.IsZero() || res.Plan.NoData {
		return
	}
	loc, err := time.LoadLocation(res.TimeZone)
	if err != nil || res.TimeZone == "" {
		loc = time.UTC
	}
	// Scope (2.0.140 lab round 6): the user EXISTS but the filtered operation count is zero in the whole retention: no "look further back?"
	// and no "no activity by the user" either: the user has no such operation. The digest knows the whole history (for template-level filters).
	var summaryFirst time.Time
	noneEver := false
	if len(others) > 0 {
		ign := map[string]bool{"time": true}
		for _, k := range res.Ignored {
			ign[k] = true
		}
		if sum, ok := s.summaryLookup(ctx, res.Plan, ign); ok {
			if sum.total == 0 {
				noneEver = true
			} else {
				summaryFirst = sum.first
			}
		}
	}
	nameList := ""
	if len(users) > 0 {
		nameList = strings.Join(askFilterNames(res.Plan, "user", users), ", ")
	}
	var lblTR, lblEN []string
	for _, f := range others {
		if f.Label.TR != "" {
			lblTR, lblEN = append(lblTR, f.Label.TR), append(lblEN, f.Label.EN)
		}
	}
	filtersTR, filtersEN := strings.Join(lblTR, ", "), strings.Join(lblEN, ", ")
	// Did the user do other things in this window (added to the sentence so it is not read as "no such user").
	var active uint64
	if len(users) > 0 && len(others) > 0 {
		_ = s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT toUInt64(sum(events)) FROM dash_facts_hourly WHERE lower(toString(db_user)) IN ? AND hour >= ? AND request_type IN ('DB_SQL','DB_ACCESS') SETTINGS max_execution_time = 30`,
			users, win.from.UTC()).Scan(&active)
	}
	if noneEver {
		if len(users) > 0 {
			res.Answer = L(fmt.Sprintf("%s kullanıcısının %s işlemi yok: kayıtlı hiçbir dönemde (son 1 yıl dahil) bulunmadı.", nameList, filtersTR),
				fmt.Sprintf("No %s by %s in any recorded period (the last year included).", filtersEN, nameList))
			if active > 0 {
				res.Answer = L(res.Answer.TR+fmt.Sprintf(" Kullanıcının son 1 yılda %s başka işlemi var.", nTR(int64(active))),
					res.Answer.EN+fmt.Sprintf(" The user has %s other events in the last year.", nEN(int64(active))))
			}
		} else {
			res.Answer = L(fmt.Sprintf("%s ile eşleşen işlem yok: kayıtlı hiçbir dönemde (son 1 yıl dahil) bulunmadı.", filtersTR),
				fmt.Sprintf("Nothing matches %s in any recorded period (the last year included).", filtersEN))
		}
		return
	}
	var earliest time.Time
	switch {
	case !summaryFirst.IsZero():
		earliest = summaryFirst // oldest event matching the filter (digest)
	case len(users) > 0:
		var n uint64
		if err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT min(hour), count() FROM dash_facts_hourly
			WHERE lower(toString(db_user)) IN ? AND hour < ? SETTINGS max_execution_time = 30`, users, win.from.UTC()).Scan(&earliest, &n); err != nil || n == 0 {
			return
		}
	default:
		v, err := s.vocab(ctx)
		if err != nil {
			return
		}
		earliest = v.MinTime
	}
	if earliest.IsZero() || earliest.Year() < 1971 || !earliest.Before(win.from) {
		return
	}
	from := time.Date(earliest.UTC().Year(), earliest.UTC().Month(), earliest.UTC().Day(), 0, 0, 0, 0, time.UTC)
	to := win.from.UTC().Add(-time.Second)
	res.OlderAvailable, res.OlderFrom, res.OlderTo = true, &from, &to
	day, dayEN := humantime.Both(humantime.Date, from.In(loc))
	switch {
	case len(users) > 0 && len(others) > 0:
		res.Answer = L(fmt.Sprintf("Son 1 yılda %s kullanıcısının %s işlemi yok. Daha eskisine bakayım mı? (Eski kayıtlar %s tarihinden başlıyor.)", nameList, filtersTR, day),
			fmt.Sprintf("No %s by %s in the last year. Shall I look further back? (Older records start on %s.)", filtersEN, nameList, dayEN))
	case len(users) > 0:
		res.Answer = L(fmt.Sprintf("Son 1 yılda %s kullanıcısının işlemi yok. Daha eskisine bakayım mı? (Eski kayıtlar %s tarihinden başlıyor.)", nameList, day),
			fmt.Sprintf("No activity by %s in the last year. Shall I look further back? (Older records start on %s.)", nameList, dayEN))
	default:
		res.Answer = L(fmt.Sprintf("Son 1 yılda bu süzgeçlerle eşleşen işlem yok. Daha eskisine bakayım mı? (Eski kayıtlar %s tarihinden başlıyor.)", day),
			fmt.Sprintf("Nothing matches these filters in the last year. Shall I look further back? (Older records start on %s.)", dayEN))
	}
	res.OlderHint = fmt.Sprintf("No events in the default last-year window, but older data exists from %s to %s. Ask the user whether to search further back "+
		"(they may change the range); only if they agree, call ask_activity again with the same question and explicit from=%s and to=%s.",
		from.Format(time.RFC3339), to.Format(time.RFC3339), from.Format(time.RFC3339), to.Format(time.RFC3339))
}

// askFilterNames: the visible values (label) of the filter, if none the given fallback.
func askFilterNames(p askPlan, key string, fallback []string) []string {
	for _, f := range p.Filters {
		if f.Key == key && strings.TrimSpace(f.Value) != "" {
			return strings.Split(f.Value, ",")
		}
	}
	return fallback
}

// askGroupCountCap: the maximum number of distinct groups counted in a grouped answer (on the raw path this many groups are read from each source).
const askGroupCountCap = 5000

// askDefaultWindow: the longest history searched when there is no explicit time in the question (last 1 year). "All" was removed in 2.0.98 (user decision): unlimited scans are dangerous on a customer's
// terabytes of data. Older is requested with an explicit date in the question ("in March 2024 ...", "between 2023-01-01 and 2023-06-30").
const askDefaultWindow = 365 * 24 * time.Hour

// askEnsureWindow: if there is no effective (not removed) time filter in the plan, adds the last-1-year filter and returns the "ignore" set to use
// (if the user removed the time filter, the last 1 year takes its place; it cannot be removed again with the same key).
func askEnsureWindow(plan *askPlan, ignore map[string]bool, now time.Time) map[string]bool {
	for _, f := range plan.Filters {
		if f.Key == "time" && !ignore["time"] {
			return ignore
		}
	}
	keep := plan.Filters[:0:0]
	for _, f := range plan.Filters {
		if f.Key != "time" {
			keep = append(keep, f)
		}
	}
	to := now.Truncate(time.Second)
	from := askDefaultFrom(to)
	f := askTimeFilter(from, to, "Son 1 yıl · varsayılan, zaman belirtilmedi", "Last 1 year · default, no time stated")
	f.auto = true
	plan.Filters = append(keep, f)
	return askWithoutTimeIgnore(ignore)
}

// askDefaultFrom: the start of the default window: the first UTC day start after 1 year ago (the window does not exceed 1 year). Because it is aligned to the day start
// the dashboard summaries (dash_facts_hourly hourly, dash_object_access daily) count the window without splitting at the boundary; "Open in report" opens with the same
// start, the counts are the same.
func askDefaultFrom(to time.Time) time.Time {
	from := to.Add(-askDefaultWindow).UTC()
	day := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	if day.Before(from) {
		day = day.AddDate(0, 0, 1)
	}
	return day
}

// askTimeFilter: the time filter (the same definition as the report: both ends included, truncated to the second). The label is "<name> (<range>)".
func askTimeFilter(from, to time.Time, nameTR, nameEN string) askFilter {
	from, to = from.Truncate(time.Second), to.Truncate(time.Second)
	// A single time: both ends are written in the same time zone and the zone's name is in the label (fix120-c: the start was written in UTC, the end in local time).
	from = from.In(to.Location())
	val := from.Format("2006-01-02 15:04") + " – " + to.Format("2006-01-02 15:04")
	zl := " " + to.Location().String()
	valTR := humantime.DateTime(from, "tr") + " – " + humantime.DateTime(to, "tr")
	valEN := humantime.DateTime(from, "en") + " – " + humantime.DateTime(to, "en")
	return askFilter{Key: "time", Kind: "time", Label: L(nameTR+" ("+valTR+zl+")", nameEN+" ("+valEN+zl+")"), Value: val,
		cond: "sql_timestamp >= ? AND sql_timestamp <= ?", args: []any{from.UTC(), to.UTC()}, from: from, to: to}
}

func askWithoutTimeIgnore(ignore map[string]bool) map[string]bool {
	if !ignore["time"] {
		return ignore
	}
	eff := make(map[string]bool, len(ignore))
	for k, v := range ignore {
		if k != "time" {
			eff[k] = v
		}
	}
	return eff
}

// errAskNoFilter: the question carries nothing the pipeline can filter on (no user, time, operation, table or SQL text, and no "most ..." grouping). It is the pipeline's one
// typed "this is not a data question I can answer" signal: Ask AI on the local model (assistant_chat_direct.go) falls back to its tool loop on exactly this error and on no text.
var errAskNoFilter = errL("sorudan bir süzgeç çıkarılamadı: kullanıcı, zaman, işlem türü, tablo ya da SQL komutu yazın", "no filter could be derived from the question: give a user, a time, an operation type, a table or a SQL command")

// askPhaseKey: a func(phase string) in the context is told when the question moves on: "understanding" (the model builds the plan) is the caller's own; askInner reports
// "running_report" once the plan is accepted and the query starts (Ask AI's pending line, assistant_chat_direct.go).
type askPhaseKey struct{}

func askPhase(ctx context.Context, phase string) {
	if f, ok := ctx.Value(askPhaseKey{}).(func(string)); ok && f != nil {
		f(phase)
	}
}

// askTally collects the model tokens the plan calls of one question used (the chat footer shows them); it travels in the context.
type askTally struct {
	mu        sync.Mutex
	In, Out   int
	Rounds    int
	LLMMillis int64
}
type askTallyKey struct{}

func (t *askTally) add(in, out int, ms int64) {
	t.mu.Lock()
	t.In, t.Out, t.Rounds, t.LLMMillis = t.In+in, t.Out+out, t.Rounds+1, t.LLMMillis+ms
	t.mu.Unlock()
}

// askWindow: the explicit window given by the caller (MCP ask_activity); narrows the question's time or replaces it if there is no time.
type askWindow struct{ From, To time.Time }
type askWindowKey struct{}

// askRuleFallbackKey: if in the context, the rule-based plan is used when there is no model (askInner).
type askRuleFallbackKey struct{}

// askApplyWindow: if the question has a time the intersection is taken (an error if the intersection is empty), otherwise the window itself becomes the time filter.
func askApplyWindow(plan *askPlan, ignore map[string]bool, w askWindow) (map[string]bool, error) {
	from, to := w.From, w.To
	keep := plan.Filters[:0:0]
	for _, f := range plan.Filters {
		if f.Key != "time" {
			keep = append(keep, f)
			continue
		}
		if !ignore["time"] {
			if f.from.After(from) {
				from = f.from
			}
			if f.to.Before(to) {
				to = f.to
			}
		}
	}
	if !to.After(from) {
		return ignore, errL("sorudaki zaman verilen pencereyle (from/to) kesişmiyor", "the question's time does not overlap the given window (from/to)")
	}
	plan.Filters = append(keep, askTimeFilter(from, to, "Pencere", "Window"))
	return askWithoutTimeIgnore(ignore), nil
}

// askReportAllFrom: the fallback start of a report whose range is unknown (normally the time filter is always there): 1 year before now.
func askReportAllFrom() time.Time { return askDefaultFrom(time.Now()) }

func (s *AssistantService) askInner(ctx context.Context, q string, ignore map[string]bool, limit int) (askResult, error) {
	started := time.Now()
	res := askResult{Query: q, Ignored: []string{}, Events: []AskEvent{}, ByVerb: []askBucket{}, ByUser: []askBucket{}, ByPeriod: []askBucket{}}
	if err := s.chErr(); err != nil {
		return res, err
	}
	zone, _ := s.a.GM.displayTimeZone(ctx)
	if zone == "" {
		zone = defaultDisplayTimeZone
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	res.TimeZone = loc.String()
	v, err := s.vocab(ctx)
	if err != nil {
		return res, errLf("veri sözlüğü okunamadı: %w", "the data dictionary could not be read: %w", err)
	}
	now := time.Now().In(loc)
	llmStarted := time.Now()
	raw, modelPlan, use, err := s.planViaModel(ctx, q, now, false, nil)
	res.LLMMS = time.Since(llmStarted).Milliseconds()
	res.LLM = &use
	if err != nil && errors.Is(err, errAssistantUnavailable) && (ctx.Value(askRuleFallbackKey{}) != nil || jobCtlOf(ctx).ruleRequested()) {
		// Create with AI: if there is no model do not block, a plan from the question rules (the user sees: "rule-based result").
		if rp, rerr := askRuleBasedPlan(q, now); rerr == nil {
			raw, err, res.RuleBased, res.LLM = rp, nil, true, nil
			modelPlan = rp
			res.RuleRequested = jobCtlOf(ctx).ruleRequested()
		}
	}
	if err != nil {
		return res, err
	}
	// Plan check (assistant_plan_check.go): what the question names against the plan; repair, one corrective re-ask, or refuse.
	questionHosts(&raw, q, v)
	problems := reconcilePlan(&raw, q, v, now)
	// A follow-up ("and yesterday?", "same for user X"): the model planned the new message alone, as for any first question; Go decides whether it continues the earlier question and merges the
	// plans (assistant_followup_merge.go). The parts of the merged plan were checked above (the new message's) or by the earlier turn (the kept ones): no corrective re-ask.
	if fu := askFollowUpFrom(ctx); fu != nil && fu.Plan != nil {
		if merged, info, followed := resolveFollowUp(raw, q, now, fu.Plan); followed {
			if info == nil {
				return res, errFollowUpUnclear // a cue and nothing that changes the earlier question: nothing to run, and nothing to ask the model either
			}
			raw, modelPlan, problems = merged, merged, nil
			res.FollowUp = info
		}
	}
	reasked := false
	if len(problems) > 0 && !res.RuleBased {
		reasked = true
		second, secondModel, use2, err2 := s.planViaModel(ctx, q, now, false, &planCorrection{prev: modelPlan, notes: problemNotes(problems)})
		if err2 == nil {
			questionHosts(&second, q, v)
			if p2 := reconcilePlan(&second, q, v, now); len(p2) == 0 {
				raw, modelPlan, use, problems = second, secondModel, use2, nil
				res.LLM = &use
			} else {
				problems = p2
			}
		}
		res.LLMMS = time.Since(llmStarted).Milliseconds()
	}
	res.LLMPlan, res.Intent = &raw, raw.Answer
	check := &AskPlanCheck{Path: "model", Reasked: reasked}
	if res.RuleBased {
		check.Path = "rule"
	} else {
		check.Repairs = planRepairs(modelPlan, raw)
		check.Path = planPath(check.Repairs)
	}
	res.PlanCheck = check
	if len(problems) > 0 {
		// No reliable query: nothing is counted. The report offered with the answer carries only the filters that were understood.
		dropProblemValues(&raw, problems)
		check.Path, check.Problems = "rejected", problemKinds(problems)
		res.Plan = resolvePlan(raw, v, loc)
		res.Answer = refusedAnswer(problems)
		res.GroupBy = raw.GroupBy
		res.TookMS = time.Since(started).Milliseconds()
		return res, nil
	}
	askPhase(ctx, "running_report")
	res.queryPhase = true
	plan := resolvePlan(raw, v, loc)
	// If there is no time in the question (or the time filter was removed) the search is limited to the last 1 year; noFilter looks at the user's own filters.
	userFilters := 0
	for _, f := range plan.Filters {
		if !ignore[f.Key] {
			userFilters++
		}
	}
	if win, ok := ctx.Value(askWindowKey{}).(askWindow); ok {
		var werr error
		if ignore, werr = askApplyWindow(&plan, ignore, win); werr != nil {
			return res, werr
		}
	}
	ignore = askEnsureWindow(&plan, ignore, now)
	// Concept filters (off-hours, sensitive, row count, service account, dormant, login sequence; assistant_concepts.go): once the time window is known.
	if cf, hints, notes := s.applyConcepts(ctx, raw, plan, ignore, loc); len(cf)+len(hints)+len(notes) > 0 {
		plan.Filters = append(plan.Filters, cf...)
		res.Hints, res.conceptNotes = hints, notes
		if len(cf) > 0 {
			userFilters++
		}
	}
	// Simple column filters (user, time, address, database, request type) go to PREWHERE: ClickHouse reads these cheap columns first, and looks at the SQL
	// text (operation type, object, meaning) only in the remaining rows. The argument order is the order in the query: first PREWHERE, then WHERE.
	var pre, where []string
	var preArgs, whereArgs []any
	for _, f := range plan.Filters {
		if ignore[f.Key] {
			res.Ignored = append(res.Ignored, f.Key)
			continue
		}
		if askPrewhereKeys[f.Key] {
			pre, preArgs = append(pre, f.cond), append(preArgs, f.args...)
		} else {
			where, whereArgs = append(where, f.cond), append(whereArgs, f.args...)
		}
	}
	res.GroupBy, res.Plan = raw.GroupBy, plan
	noFilter := userFilters == 0
	// Q&A is for SQL activity: non-SQL rows such as Guardium's own audit records (GUARDIUM_LOGIN/ACTIVITY, coming from the archive) and session
	// openings are not counted. The same request types as the summary tables (sqlTemplateCond).
	if bc := askBaseCond(plan, ignore); bc != "" {
		pre = append([]string{bc}, pre...)
	}
	if noFilter && raw.GroupBy == "" {
		return res, errAskNoFilter
	}
	// A "most" question (without filters or with only a user): from the summaries, the default last 1 year (archive included), instantly. If the question has an explicit time
	// it is scanned (the summary is hourly/daily, it cannot split an arbitrary boundary).
	if raw.GroupBy != "" {
		if users, from, ok := topUsersOnly(plan, ignore); ok {
			if r, ok := s.summaryTop(ctx, res, raw.GroupBy, users, from, loc, started); ok {
				return r, nil
			}
		}
	}
	// A question with no time given (the default last 1 year), with filters only at pattern level: instantly from the summary (assistant_summary.go). A "most" answer is not given from the summary:
	// the pattern summary counts rows (approximately), the report's count mode counts executions (2.0.54 lab: the end of the list of "users who do the most DELETE"
	// differed from the report).
	if raw.GroupBy == "" {
		if sum, ok := s.summaryLookup(ctx, plan, ignore); ok {
			return s.answerFromSummary(ctx, res, sum, ignore, loc, limit, started)
		}
	}
	// The search is always done on all events: if the range (from the oldest moment of the data to today if there is no time filter) extends beyond the hot tier
	// the source is the union of "hot rows + files in the locked archive" (the same as the Reports cold read). In the union
	// PREWHERE cannot be used: all filters go to WHERE (the argument order stays the same).
	rangeFrom, rangeTo := v.MinTime, time.Now()
	for _, f := range plan.Filters {
		if f.Key == "time" && !ignore["time"] {
			rangeFrom, rangeTo = f.from, f.to
			res.repFrom, res.repTo = f.from, f.to
		}
	}
	// Day pruning (coldtier_prune.go): the days on which a match with the filters that have a counterpart in the dashboard summary can occur; only those are read in the archive and the hot tier.
	// 2.0.61 lab: "UPDATEs made to the salary table" read all 490 archive days; the days with DML are 172.
	// Partial-class operation filter (INSERT, GRANT, ...): the facts can answer it only when no row of the base table has an effective verb different from
	// the stored one (checked while the day prune runs).
	opGuard := askOpVerbRE(plan, ignore)
	opSafeCh := make(chan bool, 1)
	if opGuard != "" && askFactsEnabled {
		go func() { opSafeCh <- s.opVerbsSafe(ctx, opGuard) }()
	}
	var prune *coldPrune
	if s.a.GM.ColdPrune != nil && !rangeFrom.IsZero() {
		fc, fa := askPruneConds(plan, ignore)
		if p, ok := s.a.GM.ColdPrune(ctx, rangeFrom.UTC(), rangeTo.UTC(), fc, fa); ok {
			prune = p
		}
	}
	// Summary path: if all the filters are in the summary, the total and distributions are read from the whole days the summary holds exactly, the raw table only on the remaining
	// days (the ends of the range, today, days the summary does not hold). 2.0.63 lab: the total of "queries from client 192.0.2.145" read
	// 28 M rows in 31 s; the same number from the summary 0.03 s.
	opVerbSafe := true
	if opGuard != "" && askFactsEnabled {
		opVerbSafe = <-opSafeCh
	}
	fp, factsOK := askFactsPlanFor(plan, ignore, raw.GroupBy, loc, rangeFrom, rangeTo, prune, opVerbSafe)
	if factsOK {
		res.factsDays = fp.fullDays
	}
	rawCtx := ctx
	switch {
	case factsOK:
		rawCtx = context.WithValue(ctx, coldDaysKey{}, fp.rawPrune)
	case prune != nil:
		rawCtx = context.WithValue(ctx, coldDaysKey{}, prune)
	}
	srcs := s.askSources(rawCtx, rangeFrom, rangeTo, pre, where, preArgs, whereArgs)
	res.Archive = srcs.archive
	from, fromArgs, args := srcs.from, srcs.fromArgs, srcs.args
	rawEmpty := factsOK && len(fp.rawDays) == 0 // no day to read raw: the whole total from the summary
	conn := s.a.GM.Repo.Conn
	ctx2, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	// The total, distributions and period in a single pass (sumMap; the same aggregate expressions are computed once in ClickHouse). The hot part is read with FINAL;
	// the partitions are merged month by month separately (do_not_merge_across_partitions_select_final: the versions of a row are always in the same month, the key
	// contains sql_timestamp).
	tz := loc.String()
	// In a "most" answer the distributions are also by execution count (like the report in count mode); in a list/count answer the row count (the report's total).
	w, fw := "toUInt64(1)", "toUInt64(events)"
	if _, ok := askGroupExprs[raw.GroupBy]; ok {
		w, fw = "toUInt64(event_count)", "toUInt64(execs)"
	}
	aggSel := func(wt, ts string) string {
		return `SELECT count(),
			tupleElement(sumMap([if(verb = '', toString(request_type), upper(verb))], [` + wt + `]), 1), tupleElement(sumMap([if(verb = '', toString(request_type), upper(verb))], [` + wt + `]), 2),
			tupleElement(sumMap([toString(db_user)], [` + wt + `]), 1), tupleElement(sumMap([toString(db_user)], [` + wt + `]), 2),
			tupleElement(sumMap([formatDateTime(toDate(` + ts + `, ?), '%Y-%m-%d')], [` + wt + `]), 1), tupleElement(sumMap([formatDateTime(toDate(` + ts + `, ?), '%Y-%m-%d')], [` + wt + `]), 2),
			tupleElement(sumMap([formatDateTime(toStartOfMonth(` + ts + `, ?), '%Y-%m')], [` + wt + `]), 1), tupleElement(sumMap([formatDateTime(toStartOfMonth(` + ts + `, ?), '%Y-%m')], [` + wt + `]), 2),
			if(count() = 0, 0, toInt64(toUnixTimestamp(min(` + ts + `)))), if(count() = 0, 0, toInt64(toUnixTimestamp(max(` + ts + `))))`
	}
	// The newest events are read at the same time as the aggregation. If there is pruning, the days to read are read with windows starting from the newest (1, 2, 4, ... days):
	// it stops when the list is full, the whole history is not scanned (2.0.63 lab: for the newest 5 events of the same question 24 M hot rows were read with FINAL, 25 s).
	// If there is no pruning first the hot tier, if it does not fill only the cold tier.
	type eventsResult struct {
		ev  []AskEvent
		err error
	}
	eventsCh := make(chan eventsResult, 1)
	go func() {
		if prune != nil {
			ev, err := s.askEventsByDays(ctx2, prune, rangeFrom, rangeTo, pre, where, preArgs, whereArgs, limit, false)
			eventsCh <- eventsResult{ev, err}
			return
		}
		if srcs.hotFrom == "" {
			ev, err := s.listEvents(ctx2, from, fromArgs, limit)
			eventsCh <- eventsResult{ev, err}
			return
		}
		ev, err := s.listEvents(ctx2, srcs.hotFrom, srcs.hotFromArgs, limit)
		if err == nil && len(ev) < limit {
			var older []AskEvent
			if older, err = s.listEvents(ctx2, srcs.coldFrom, args, limit-len(ev)); err == nil {
				ev = append(ev, older...)
			}
		}
		eventsCh <- eventsResult{ev, err}
	}()
	// The "most" grouping runs at the same time as the aggregate query (both read the whole range; the duration is the longest instead of the sum). On the summary path the raw
	// part is grouped without a limit (when the first 10 of the two parts are merged the correct first 10 does not come out).
	type groupResult struct {
		buckets []askBucket
		total   int // number of distinct groups (the row count in the report's count mode; its upper bound is askGroupCountCap)
		err     error
	}
	groupCh := make(chan groupResult, 1)
	groupExpr, grouped := askGroupExprs[raw.GroupBy]
	if grouped {
		go func() {
			var out groupResult
			counts := map[string]uint64{}
			add := func(q string, qa []any) error {
				grows, err := conn.Query(ctx2, q, qa...)
				if err != nil {
					return err
				}
				defer grows.Close()
				for grows.Next() {
					var b askBucket
					if err := grows.Scan(&b.Key, &b.Count); err != nil {
						return err
					}
					counts[b.Key] += b.Count
				}
				return grows.Err()
			}
			lim := fmt.Sprintf(" LIMIT %d", askGroupCountCap+1)
			if factsOK {
				lim = ""
				out.err = add(`SELECT k, toUInt64(sum(ec)) AS c FROM (SELECT `+fp.groupExpr+` AS k, execs AS ec FROM `+fp.table+` WHERE `+fp.where+`) WHERE k != '' GROUP BY k SETTINGS max_execution_time = 120`, fp.args)
			}
			if out.err == nil && !rawEmpty {
				out.err = add(`SELECT k, toUInt64(sum(ec)) AS c FROM (SELECT `+groupExpr+` AS k, event_count AS ec FROM `+from+`) WHERE k != '' GROUP BY k ORDER BY c DESC, k`+lim+` SETTINGS max_execution_time = 120, do_not_merge_across_partitions_select_final = 1`, fromArgs)
			}
			for k, c := range counts {
				out.buckets = append(out.buckets, askBucket{Key: k, Count: c})
			}
			out.total = len(out.buckets)
			sort.Slice(out.buckets, func(i, j int) bool {
				return out.buckets[i].Count > out.buckets[j].Count || out.buckets[i].Count == out.buckets[j].Count && out.buckets[i].Key < out.buckets[j].Key
			})
			if len(out.buckets) > 10 {
				out.buckets = out.buckets[:10]
			}
			groupCh <- out
		}()
	}
	verbM, userM, dayM, monM := map[string]uint64{}, map[string]uint64{}, map[string]uint64{}, map[string]uint64{}
	var minTs, maxTs int64 // first and last matching time (unix seconds) over the facts part and the raw part
	var execTotal uint64
	scanAgg := func(q string, qa []any) error {
		var n uint64
		var verbK, userK, dayK, monK []string
		var verbC, userC, dayC, monC []uint64
		var lo, hi int64
		var ex uint64
		if err := conn.QueryRow(ctx2, q, qa...).Scan(&n, &verbK, &verbC, &userK, &userC, &dayK, &dayC, &monK, &monC, &lo, &hi, &ex); err != nil {
			return err
		}
		res.Total += n
		execTotal += ex
		if n > 0 {
			if minTs == 0 || lo < minTs {
				minTs = lo
			}
			if hi > maxTs {
				maxTs = hi
			}
		}
		for _, kv := range []struct {
			m map[string]uint64
			k []string
			c []uint64
		}{{verbM, verbK, verbC}, {userM, userK, userC}, {dayM, dayK, dayC}, {monM, monK, monC}} {
			for i := range kv.k {
				kv.m[kv.k[i]] += kv.c[i]
			}
		}
		return nil
	}
	if factsOK {
		// The summary rows are hourly: the event count is summed instead of count().
		q := strings.Replace(aggSel(fw, "hour"), "SELECT count(),", "SELECT toUInt64(sum(events)),", 1) + `, toUInt64(sum(execs)) FROM ` + fp.table + ` WHERE ` + fp.where + ` SETTINGS max_execution_time = 120`
		if err := scanAgg(q, append([]any{tz, tz, tz, tz}, fp.args...)); err != nil {
			return res, err
		}
	}
	if !rawEmpty {
		q := aggSel(w, "sql_timestamp") + `, toUInt64(sum(event_count)) FROM ` + from + ` SETTINGS max_execution_time = 120, do_not_merge_across_partitions_select_final = 1`
		if err := scanAgg(q, append([]any{tz, tz, tz, tz}, fromArgs...)); err != nil {
			return res, err
		}
	}
	if res.Total == 0 {
		res.Answer = answerText(res, loc)
		res.TookMS = time.Since(started).Milliseconds()
		return res, nil
	}
	top := func(m map[string]uint64, n int) []askBucket {
		out := make([]askBucket, 0, len(m))
		for k, c := range m {
			if c > 0 {
				out = append(out, askBucket{Key: k, Count: c})
			}
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].Count > out[j].Count || out[i].Count == out[j].Count && out[i].Key < out[j].Key
		})
		if n > 0 && len(out) > n {
			out = out[:n]
		}
		return out
	}
	res.ByVerb, res.ByUser = top(verbM, 10), top(userM, 10)
	rowTotal := res.Total // row count (in a grouped answer it is the total execution count)
	if grouped {
		// A "most" answer is by execution count (sum(event_count); the summary path and the report's count mode are the same): the total is also the execution count.
		res.Total = execTotal
		g := <-groupCh
		if g.err != nil {
			return res, g.err
		}
		res.ByGroup = g.buckets
		res.GroupCount, res.GroupCountCapped = min(g.total, askGroupCountCap), g.total > askGroupCountCap
	}
	evr := <-eventsCh
	if evr.err != nil {
		return res, evr.err
	}
	res.Events = evr.ev
	if rowTotal > uint64(len(res.Events)) {
		// The event list starts at the newest and is limited: the first event is read separately (with a prune: windows from the oldest day; without:
		// the cold part first). Count, last and top answers do not use it, so it is not read (lab 2.0.140: this scan read the oldest day, a 12.9 M row
		// archive day, 55 s).
		switch {
		case !askNeedsFirst(res.Intent):
		case prune != nil:
			if ev, err := s.askEventsByDays(ctx2, prune, rangeFrom, rangeTo, pre, where, preArgs, whereArgs, 1, true); err == nil && len(ev) > 0 {
				res.First = &ev[0]
			}
		default:
			if srcs.coldFrom != "" {
				res.First = s.firstEvent(ctx2, srcs.coldFrom, args)
			}
			if res.First == nil {
				res.First = s.firstEvent(ctx2, from, fromArgs)
			}
		}
	} else if len(res.Events) > 0 {
		e := res.Events[len(res.Events)-1]
		res.First = &e
	}
	// Span of the matching events: from the aggregates (hour precision on the facts part); with the first event known, from the first and last event.
	spanSec := int64(0)
	if maxTs > minTs {
		spanSec = maxTs - minTs
	}
	if factsOK && res.First != nil && len(res.Events) > 0 {
		spanSec = int64(res.Events[0].Time.Sub(res.First.Time) / time.Second)
	}
	// Period distribution: monthly if the range is longer than 62 days, otherwise daily (the keys are already sortable text: yyyy-mm[-dd]).
	res.Period = "day"
	pm := dayM
	if spanSec > 62*24*3600 {
		res.Period, pm = "month", monM
	}
	res.ByPeriod = top(pm, 0)
	sort.Slice(res.ByPeriod, func(i, j int) bool { return res.ByPeriod[i].Key < res.ByPeriod[j].Key })
	res.Answer = answerText(res, loc)
	res.TookMS = time.Since(started).Milliseconds()
	return res, nil
}

// askPruneConds: the summary conditions of day pruning (filters that have an exact counterpart in the summary). If SQL executions were asked the operation type prunes with the summary's
// command class (cls); the summary's verb column is the raw verb, and on unresolved restore rows it can differ from the effective verb.
func askPruneConds(plan askPlan, ignore map[string]bool) ([]string, []any) {
	var fc []string
	var fa []any
	bc := askBaseCond(plan, ignore)
	if bc != "" {
		fc = append(fc, bc)
	}
	for _, f := range plan.Filters {
		switch {
		case ignore[f.Key]:
		case askFactsKeys[f.Key] && askFactsCondOK(f):
			fc, fa = append(fc, f.cond), append(fa, f.args...)
		case f.factsCond != "" && bc == askSQLEventsCond:
			fc, fa = append(fc, f.factsCond), append(fa, f.factsArgs...)
		}
	}
	return fc, fa
}

// askFactsKeys: filters whose condition can be written exactly with the dashboard summary's columns (user, database, client IP, failed).
var askFactsKeys = map[string]bool{"user": true, "database": true, "client": true, "status": true}

// askFactsCondOK: the filter condition is exactly the same in the summary. The client filter only by IP (there is no client name in the summary).
func askFactsCondOK(f askFilter) bool {
	if f.Key == "client" {
		return strings.HasPrefix(f.cond, "client_ip IN ?") && !strings.Contains(f.cond, " OR ")
	}
	return true
}

// askFactsExactOK: the filter has an exact counterpart in the facts table: user, database, client IP, failed (same condition), and the operation filter
// (cls + verb pattern; the partial-verb form only when opVerbSafe: the facts hold the stored verb, which is the effective one on this installation).
func askFactsExactOK(f askFilter, opVerbSafe bool) bool {
	if f.Key == "op" {
		return f.factsExact != "" && (f.opVerbRE == "" || opVerbSafe)
	}
	return askFactsKeys[f.Key] && askFactsCondOK(f)
}

// askNeedsFirst: the answer text or the list of this answer form uses the oldest matching event. Count, last and top answers do not.
func askNeedsFirst(intent string) bool {
	return intent != "count" && intent != "last" && intent != "top"
}

// askOpVerbRE: the verb pattern of the partial-class operation filter of the plan ("" when there is none or it is ignored).
func askOpVerbRE(plan askPlan, ignore map[string]bool) string {
	for _, f := range plan.Filters {
		if f.Key == "op" && !ignore["op"] && f.opVerbRE != "" {
			return f.opVerbRE
		}
	}
	return ""
}

// opVerbsSafe: the facts table holds the STORED verb of a row; the report matches the EFFECTIVE verb (a restore row whose verb is empty or not yet resolved takes it
// from the sentence mapping or the first SQL word). They differ only on such restore rows. True when no row of the base table matches the verb pattern under
// one of the two verbs and not under the other; the cheap predicate of the ambiguous rows comes first (PREWHERE), the effective verb is evaluated only on them.
// A read error answers false (the raw read is the report's own definition).
func (s *AssistantService) opVerbsSafe(ctx context.Context, re string) bool {
	// The predicate is built exactly as the report's own verb filter builds it (factsExactMatch on the same operand: the report's "Open in report" carries the
	// pattern as its verb filter), so the question and the count of its report share ONE probe through the cache (verb_guard_cache.go). It also covers the
	// Turkish dotted-I spellings the report matches (a superset of the pattern: the guard is never weaker than before).
	effCond, effArgs, _ := factsExactMatch("toString("+guardiumEffectiveVerbExpr+")", "regex", re, nil)
	storedCond, storedArgs, _ := factsExactMatch("toString(verb)", "regex", re, nil)
	return s.a.GM.verbFactsSafe(ctx, effCond, effArgs, storedCond, storedArgs)
}

// verbFactsSafe: the one guard for every facts answer that filters on the verb (the assistant's partial-class operation questions and the report's exact
// count). effCond / storedCond are the SAME predicate built on the effective verb expression and on the stored verb column. True when no restore row of the
// base table matches under one of the two and not under the other; the cheap predicate of the ambiguous rows comes first (PREWHERE), the effective verb is
// evaluated only on them. A read error answers false (the raw read is the report's own definition).
func (gm *GuardiumManager) verbFactsSafe(ctx context.Context, effCond string, effArgs []any, storedCond string, storedArgs []any) bool {
	pre := "startsWith(source, 'restore:')"
	if guardiumEffectiveVerbExpr != legacyEffectiveVerbExpr { // resolved columns: stored verb is the effective one for resolved rows with a verb
		pre = "(meta_resolved != 1 OR toString(verb) = '')"
	}
	args := append(append([]any{}, effArgs...), storedArgs...)
	// The result depends only on the restore rows: remembered until they change and shared between concurrent callers (verb_guard_cache.go).
	return gm.verbFactsSafeCached(ctx, effCond, effArgs, storedCond, storedArgs, func(ctx context.Context) (bool, error) {
		var n uint64
		err := gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM (SELECT 1 FROM global_db_activity_logs PREWHERE `+pre+` WHERE `+askSQLEventsCond+
			` AND startsWith(source, 'restore:') AND (`+effCond+`) != (`+storedCond+`) LIMIT 1) SETTINGS max_execution_time = 20, log_comment = '`+verbGuardProbeComment+`'`, args...).Scan(&n)
		return n == 0, err
	})
}

// askFactsEnabled: the summary path is on (tests turn it off to compare with the raw read).
var askFactsEnabled = true

// askFactsPlan: the scope of the summary path. where/args: the summary's whole days and filters; rawPrune: the days to read raw (the ends of the range, days
// the summary does not hold or that have an unmerged block file).
type askFactsPlan struct {
	fullDays int
	// table: the dashboard summary or (server/engine/client name filter, server/program group) the dimension summary; groupExpr: the expression of the "most" dimension in that table.
	table, groupExpr string
	where            string
	args             []any
	rawDays          map[string]bool
	// rawPrune: the day set of the raw read (the same set in the archive and the hot tier).
	rawPrune *coldPrune
}

// askFactsPlanFor: is the question suitable for the summary path? Conditions: SQL executions (not violations), all filters in the summary (time included), the grouping
// dimension in the summary, the display time zone's offset is a whole hour (the summary is hourly), pruning could be done. Summary: the dashboard summary; if the filter or group is not
// in it (server, engine, client name; server/program group) the dimension summary. Whole day: the UTC day is entirely in the range and in the prune's exact (in the dimension summary
// dimsExact) set. Raw part: the whole days are removed from the days the pruning says to read (where a match can occur or that cannot be verified).
func askFactsPlanFor(plan askPlan, ignore map[string]bool, groupBy string, loc *time.Location, from, to time.Time, p *coldPrune, opVerbSafe bool) (askFactsPlan, bool) {
	var fp askFactsPlan
	if !askFactsEnabled || p == nil || askBaseCond(plan, ignore) != askSQLEventsCond || from.IsZero() {
		return fp, false
	}
	for _, t := range []time.Time{from, to, time.Now()} {
		if _, off := t.In(loc).Zone(); off%3600 != 0 {
			return fp, false
		}
	}
	// First the dashboard summary; if the filter or group is not in it the dimension summary (dash_dims.go).
	var conds []string
	var cargs []any
	factsOK := groupBy == "" || groupBy == "user" || groupBy == "database" || groupBy == "client" || groupBy == "operation"
	for _, f := range plan.Filters {
		if !ignore[f.Key] && f.Key != "time" && !askFactsExactOK(f, opVerbSafe) {
			factsOK = false
		}
	}
	days := p.exact
	fp.table, fp.groupExpr = "dash_facts_hourly", askGroupExprs[groupBy]
	if !factsOK {
		if _, ok := askDimsGroupExprs[groupBy]; !ok && groupBy != "" {
			return fp, false
		}
		days, fp.table, fp.groupExpr = p.dimsExact, "dash_dims_hourly", askDimsGroupExprs[groupBy]
	}
	for _, f := range plan.Filters {
		switch {
		case ignore[f.Key] || f.Key == "time":
		case factsOK && f.Key == "op":
			conds, cargs = append(conds, f.factsExact), append(cargs, f.factsExactArgs...)
		case factsOK:
			conds, cargs = append(conds, f.cond), append(cargs, f.args...)
		default:
			c, ok := askDimsCond(f)
			if !ok {
				return fp, false
			}
			conds, cargs = append(conds, c), append(cargs, f.args...)
		}
	}
	var full []uint32
	for d := range days {
		ds, err := time.Parse("20060102", d)
		if err != nil {
			continue
		}
		if !ds.Before(from.UTC()) && !ds.Add(24*time.Hour-time.Millisecond).After(to.UTC()) {
			n, _ := strconv.ParseUint(d, 10, 32)
			full = append(full, uint32(n))
		}
	}
	if len(full) == 0 {
		return fp, false
	}
	sort.Slice(full, func(i, j int) bool { return full[i] < full[j] })
	isFull := make(map[string]bool, len(full))
	for _, d := range full {
		isFull[strconv.FormatUint(uint64(d), 10)] = true
	}
	fp.rawDays = map[string]bool{}
	for _, m := range []map[string]bool{p.coldDays, p.hotDays, p.blockDays} {
		for d := range m {
			if !isFull[d] {
				fp.rawDays[d] = true
			}
		}
	}
	first, _ := time.Parse("20060102", strconv.FormatUint(uint64(full[0]), 10))
	last, _ := time.Parse("20060102", strconv.FormatUint(uint64(full[len(full)-1]), 10))
	fp.where = "hour >= ? AND hour < ? AND toYYYYMMDD(hour, 'UTC') IN ? AND " + askSQLEventsCond
	fp.args = []any{first, last.Add(24 * time.Hour), full}
	if len(conds) > 0 {
		fp.where += " AND " + strings.Join(conds, " AND ")
		fp.args = append(fp.args, cargs...)
	}
	fp.fullDays = len(full)
	fp.rawPrune = &coldPrune{coldDays: fp.rawDays, hotCond: dayRangesCond(fp.rawDays), hotDays: fp.rawDays}
	return fp, true
}

// askSourceSet: the sources of a read. from: the union (or only hot) source + filter; hotFrom/coldFrom: only the hot / only the cold part of the union (empty if there is no union).
// fromArgs/hotFromArgs: the keyed FINAL's arguments come first; args: only the cold part and the plain source.
type askSourceSet struct {
	from, hotFrom, coldFrom string
	fromArgs, hotFromArgs   []any
	args                    []any
	archive                 bool
}

// askSources: the sources of the [from, to] range with the pruning in the context. If there is a text/operation type filter (with a cheap pre-filter; it is selective) the hot
// part is read with a keyed FINAL: matching keys are found without FINAL, FINAL is applied only to them (the same as the report's count mode). 2.0.60
// lab: the aggregate and event queries of the answer to "UPDATEs made to the salary table" read 24 M hot rows with FINAL and took 60 s each.
func (s *AssistantService) askSources(ctx context.Context, from, to time.Time, pre, where []string, preArgs, whereArgs []any) askSourceSet {
	var out askSourceSet
	src := "global_db_activity_logs"
	var hotSrc, coldSrc string
	if s.a.GM.ColdSource != nil && !from.IsZero() {
		if sub, ok := s.a.GM.ColdSource(ctx, from.UTC(), to.UTC()); ok {
			src, out.archive = "("+sub+") AS global_db_activity_logs", true
			where, pre = append(append([]string{}, pre...), where...), nil
			if hot, cold, ok := strings.Cut(sub, coldHotSep); ok {
				hotSrc, coldSrc = "("+hot+") AS global_db_activity_logs", "("+cold+") AS global_db_activity_logs"
			}
		} else if hc := hotPruneFrom(ctx); hc != "" {
			src = "(SELECT * FROM global_db_activity_logs FINAL WHERE " + hc + ") AS global_db_activity_logs"
			where, pre = append(append([]string{}, pre...), where...), nil
		}
	}
	unwrap := func(x string) string {
		return strings.TrimSuffix(strings.TrimPrefix(x, "("), ") AS global_db_activity_logs")
	}
	var hotArgs []any
	if len(pre) == 0 && askKeyedFinal(where) {
		cond := strings.Join(where, " AND ")
		if hotSrc != "" {
			if k, ok := keyedHotSub(unwrap(hotSrc), cond); ok {
				hotSrc = "(" + k + ") AS global_db_activity_logs"
				src = "(" + k + coldHotSep + unwrap(coldSrc) + ") AS global_db_activity_logs"
				hotArgs = append(append([]any{}, preArgs...), whereArgs...)
			}
		} else if k, ok := keyedHotSub(unwrap(src), cond); ok {
			src = "(" + k + ") AS global_db_activity_logs"
			hotArgs = append(append([]any{}, preArgs...), whereArgs...)
		}
	}
	build := func(src string) string {
		from := src
		if len(pre) > 0 {
			from += " PREWHERE " + strings.Join(pre, " AND ")
		}
		if len(where) > 0 {
			from += " WHERE " + strings.Join(where, " AND ")
		}
		return from
	}
	out.args = append(append([]any{}, preArgs...), whereArgs...)
	out.from, out.fromArgs = build(src), append(append([]any{}, hotArgs...), out.args...)
	if hotSrc != "" {
		out.hotFrom, out.coldFrom, out.hotFromArgs = build(hotSrc), build(coldSrc), out.fromArgs
	}
	return out
}

// askEventsByDays: the newest (asc: oldest) limit events from the days the pruning says to read (hot, archive, unmerged block). The days are read with windows that start from the newest
// (asc: oldest) and double at each step; it stops when the list is full. The window's days are also added to each window's outer filter: unmerged block files are read in every window, their rows count only in
// the window of their own day.
func (s *AssistantService) askEventsByDays(ctx context.Context, p *coldPrune, from, to time.Time, pre, where []string, preArgs, whereArgs []any, limit int, asc bool) ([]AskEvent, error) {
	set := map[string]bool{}
	for _, m := range []map[string]bool{p.coldDays, p.hotDays, p.blockDays} {
		for d := range m {
			set[d] = true
		}
	}
	lo, hi := from.UTC().Add(-24*time.Hour).Format("20060102"), to.UTC().Add(24*time.Hour).Format("20060102")
	var days []string
	for d := range set {
		if d >= lo && d <= hi {
			days = append(days, d)
		}
	}
	sort.Strings(days)
	if !asc {
		for i, j := 0, len(days)-1; i < j; i, j = i+1, j-1 {
			days[i], days[j] = days[j], days[i]
		}
	}
	out := []AskEvent{}
	for i, step := 0, 1; i < len(days) && len(out) < limit; step *= 2 {
		j := askEventWindowEnd(days, i, step, p.dayTotals)
		win := days[i:j]
		i = j
		wset := make(map[string]bool, len(win))
		wFrom, wTo := to, from
		for _, d := range win {
			wset[d] = true
			if t, err := time.Parse("20060102", d); err == nil {
				if t.Before(wFrom) {
					wFrom = t
				}
				if e := t.Add(24 * time.Hour); e.After(wTo) {
					wTo = e
				}
			}
		}
		if wFrom.Before(from) {
			wFrom = from
		}
		if wTo.After(to) {
			wTo = to
		}
		wctx := context.WithValue(ctx, coldDaysKey{}, &coldPrune{coldDays: wset, hotCond: dayRangesCond(wset), hotDays: wset})
		dayCond := "toYYYYMMDD(sql_timestamp, 'UTC') IN (" + strings.Join(win, ",") + ")"
		srcs := s.askSources(wctx, wFrom, wTo, pre, append(append([]string{}, where...), dayCond), preArgs, whereArgs)
		if asc {
			if e := s.firstEvent(ctx, srcs.from, srcs.fromArgs); e != nil {
				out = append(out, *e)
			}
			continue
		}
		ev, err := s.listEvents(ctx, srcs.from, srcs.fromArgs, limit-len(out))
		if err != nil {
			return out, err
		}
		out = append(out, ev...)
	}
	return out, nil
}

// askEventWindowRows (a variable so a test can lower it) bounds the rows one window of the newest-events read touches (sum of the facts' day totals of its days).
var askEventWindowRows uint64 = 250_000

// askEventWindowEnd: the end (exclusive) of the window that starts at days[i]. A window covers `step` days (the step doubles per round), but never
// more days than keep its facts day totals under askEventWindowRows, and always at least one day. Lab 2.0.140 (node 1, 2 CPUs): the second round
// of "how many INSERT in the last year" read the two busiest days together (1.0 M rows, 2.2-3.0 s) although the newest of them alone (0.5 M rows,
// 1.1-1.3 s) already held the 25 events the list needs. Smaller windows return the same events: the windows are consecutive day ranges in
// newest-first order, so the concatenation is the same newest-first list.
func askEventWindowEnd(days []string, i, step int, totals map[string]uint64) int {
	j := i + step
	if j > len(days) || step >= 256 {
		j = len(days)
	}
	if len(totals) == 0 {
		return j
	}
	var rows uint64
	for k := i; k < j; k++ {
		rows += totals[days[k]]
		if rows > askEventWindowRows && k > i {
			return k
		}
	}
	return j
}

// askKeyedFinal: the filter has a cheap pre-filter (multiSearch/position: operation type, object, text); the number of matching keys is small.
// Address/user filters can give millions of keys: for them plain FINAL is read (the same criterion as the report's count mode).
func askKeyedFinal(where []string) bool {
	for _, c := range where {
		if strings.Contains(c, "multiSearch") || strings.Contains(c, "position(") {
			return true
		}
	}
	return false
}

// askHotFinalPrefix: the form of the hot part (ColdSource / pruning).
const askHotFinalPrefix = "SELECT * FROM global_db_activity_logs FINAL WHERE "

// keyedHotSub limits the hot part "SELECT * FROM global_db_activity_logs FINAL WHERE X" to the keys that have a version matching the filter alone. The key query
// reads without FINAL (old versions are also candidates); the outer filter is applied again on the FINAL rows.
func keyedHotSub(hot, cond string) (string, bool) {
	x, ok := strings.CutPrefix(hot, askHotFinalPrefix)
	if !ok { // the hot part that also selects the flag columns (flagUnionHot)
		x, ok = strings.CutPrefix(hot, "SELECT *"+flagUnionHot()+" FROM global_db_activity_logs FINAL WHERE ")
	}
	if !ok || strings.Contains(x, coldHotSep) || cond == "" {
		return "", false
	}
	return hot + " AND (sql_timestamp, log_id) IN (SELECT sql_timestamp, log_id FROM global_db_activity_logs WHERE " + x + " AND " + cond + ")", true
}

// askPrewhereKeys: cheap, selective column filters (PREWHERE).
var askPrewhereKeys = map[string]bool{"time": true, "user": true, "server": true, "client": true, "database": true, "status": true, "violation": true}

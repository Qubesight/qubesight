// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/llm"
)

// assistantPlan is the query plan the language model extracts from the question (only what is in the question; names as written).
type assistantPlan struct {
	Users          []string `json:"users"`
	Databases      []string `json:"databases"`
	Objects        []string `json:"objects"`
	Servers        []string `json:"servers"`
	Clients        []string `json:"clients"`
	Engines        []string `json:"engines"`
	Operations     []string `json:"operations"`
	SQLContains    []string `json:"sql_contains"`
	From           string   `json:"from"`
	To             string   `json:"to"`
	FailedOnly     bool     `json:"failed_only"`
	ViolationsOnly bool     `json:"violations_only"`
	// GroupBy: for "most ..." questions (answer = "top"): the dimension the count is grouped by.
	GroupBy string `json:"group_by"`
	Answer  string `json:"answer"`
	// 2.0.119 concepts (assistant_concepts.go). The model proposes, dropped if the question rule does not confirm; on the rule-based path only the question rule fills.
	TimeOfDay   string   `json:"time_of_day,omitempty"`  // off_hours | weekend | business_hours
	Sensitive   []string `json:"sensitive,omitempty"`    // all | pii | pci | phi | fin | cred | kvkk | gdpr | pcidss | hipaa | bddk | sox
	MinRows     int64    `json:"min_rows,omitempty"`     // returned/affected row count at least (inclusive)
	RowsKind    string   `json:"rows_kind,omitempty"`    // returned | affected | any (only from the question rule)
	AccountKind string   `json:"account_kind,omitempty"` // service | non_service
	Dormant     bool     `json:"dormant,omitempty"`      // uykudaki / az etkin hesaplar
	Sequence    string   `json:"sequence,omitempty"`     // failed_then_success
	// LoginFailed: "failed login" is a login event filter (not failed SQL); only from the question rule (fix120-c).
	LoginFailed bool `json:"login_failed,omitempty"`
}

var errAssistantUnavailable = errL("asistan sunucusuna ulaşılamadı", "the assistant server could not be reached")

var assistantOps = []string{"select", "insert", "update", "delete", "dml", "ddl", "dcl", "drop", "truncate", "create", "alter", "grant", "revoke", "exec"}
var assistantAnswers = []string{"list", "count", "first", "last", "when", "top"}
var assistantGroupBys = []string{"user", "database", "object", "server", "client", "program", "operation"}
var assistantEngines = []string{"ORACLE", "SQLSERVER", "POSTGRESQL", "MYSQL", "MONGODB", "COUCHBASE", "DB2", "HANA"}

// assistantPlanSchema is the plan's JSON schema. Field ORDER matters: when llama.cpp turns the schema into a grammar it lists the properties in the given order
// and the model can write only in that order. A Go map is sorted alphabetically ("sql_contains" before "users"): when the model wrote the user it could not
// return to the SQL command and made up one of the empty fields (violations_only) (2.0.31 lab). The order is the same as in the examples.
func assistantPlanSchema() json.RawMessage {
	strs := `{"type":"array","items":{"type":"string"},"maxItems":8}`
	enumArr := func(vals []string) string {
		b, _ := json.Marshal(vals)
		return `{"type":"array","items":{"type":"string","enum":` + string(b) + `},"maxItems":8}`
	}
	enumStr := func(vals []string) string {
		b, _ := json.Marshal(vals)
		return `{"type":"string","enum":` + string(b) + `}`
	}
	props := []struct{ k, v string }{
		{"users", strs}, {"databases", strs}, {"objects", strs}, {"servers", strs}, {"clients", strs},
		{"engines", enumArr(assistantEngines)}, {"operations", enumArr(assistantOps)}, {"sql_contains", strs},
		{"group_by", enumStr(assistantGroupBys)},
		{"sensitive", enumArr(assistantSensitiveNames)}, {"min_rows", `{"type":"integer"}`}, {"account_kind", enumStr(assistantAccountKinds)},
		{"dormant", `{"type":"boolean"}`}, {"sequence", enumStr(assistantSequences)},
		{"from", `{"type":"string"}`}, {"to", `{"type":"string"}`}, {"time_of_day", enumStr(assistantTimeOfDay)},
		{"failed_only", `{"type":"boolean"}`}, {"violations_only", `{"type":"boolean"}`},
		{"answer", enumStr(assistantAnswers)},
	}
	parts := make([]string, len(props))
	for i, p := range props {
		parts[i] = `"` + p.k + `":` + p.v
	}
	// Only the answer form is required: not writing empty fields shortens the output (and the time).
	return json.RawMessage(`{"type":"object","properties":{` + strings.Join(parts, ",") + `},"required":["answer"]}`)
}

const assistantSystemPrompt = `You turn a question about database activity logs (Turkish or English) into a JSON query plan. Never answer the question and never write SQL; extract only what the question states and leave everything else out.
- users: concrete database user names only, exactly as the name is written but without any Turkish suffix or apostrophe part. Generic words such as "kullanıcılar", "users", "kim", "who" are not names: then leave users out.
- objects: concrete table or collection names only (never the words "table", "tablo"). databases, servers (server IPs or host names), clients (client IPs or host names) likewise.
- engines: only if a database product is named.
- operations: only if the question asks about a kind of operation: select (reads, okuma), insert, update, delete, dml, ddl, dcl (privileges), drop, truncate, create, alter, grant, revoke, exec (procedure calls).
- sql_contains: exact SQL phrases in upper case when the question names a specific command, e.g. "DROP DATABASE", "TRUNCATE TABLE", "XP_CMDSHELL", "ALTER SERVER ROLE".
- from / to: dates "YYYY-MM-DD" (or "YYYY-MM-DD HH:MM"), BOTH INCLUSIVE. Today is %s (%s). A year means its first and last day; a month means its first and last day; "dün"/"yesterday" = %s to %s; "geçen ay"/"last month" = %s to %s; "bu ay" = %s to %s. "son N gün/hafta/ay/yıl" / "last N days/weeks/months/years" = the N units ending today, both days included (never one more day): "son 1 yıl" / "last year" = %s to %s, "son 30 gün" / "last 30 days" = %s to %s. Leave both out if no time is mentioned.
- failed_only: failed or erroneous statements. violations_only: policy violations.
- group_by with answer "top": when the question asks which user / table / database / server / client / program / operation has the most activity ("en çok", "en fazla", "most", "top"): user, object, database, server, client, program or operation. A question may have no other field then.
- sensitive: only if the question names sensitive data: all (sensitive / hassas), pii (personal data), pci (card numbers), phi (health), fin (financial), cred (credentials), kvkk, gdpr, pcidss, hipaa, bddk, sox.
- time_of_day: off_hours (outside business hours / mesai dışı), weekend (hafta sonu), business_hours (during business hours); only if stated.
- min_rows: a number, only if the question gives a row-count threshold ("over 100,000 rows", "100 binden fazla satır"). account_kind: service or non_service, only if service accounts are mentioned. dormant: true only for dormant / rarely used accounts. sequence: "failed_then_success" only for failed logins followed by a successful login.
- answer: "when" if it asks when, "count" if how many, "first" / "last" for the first / last or most recent time, "top" for the most active, otherwise "list".`

// assistantShots: example question -> plan pairs. Names in the lab data are deliberately not used (the model may copy the name in the example).
var assistantShots = []struct{ q, plan string }{
	{"zeynep kullanıcısı ne zaman truncate table çalıştırmış?", `{"users":["zeynep"],"sql_contains":["TRUNCATE TABLE"],"answer":"when"}`},
	{"personel tablosunu okuyan kullanıcılar", `{"objects":["personel"],"operations":["select"],"answer":"list"}`},
	{"2025'te kaç tane başarısız sorgu oldu?", `{"from":"2025-01-01","to":"2025-12-31","failed_only":true,"answer":"count"}`},
	{"Şubat 2026'da 10.0.0.5 sunucusundaki DML'ler", `{"servers":["10.0.0.5"],"operations":["dml"],"from":"2026-02-01","to":"2026-02-28","answer":"list"}`},
	{"en çok sorgu çalıştıran kullanıcı kim?", `{"group_by":"user","answer":"top"}`},
	{"Ocak 2026'da en çok hata alan tablolar", `{"group_by":"object","from":"2026-01-01","to":"2026-01-31","failed_only":true,"answer":"top"}`},
	{"mesai dışında hassas tabloları okuyan kullanıcılar", `{"operations":["select"],"sensitive":["all"],"time_of_day":"off_hours","answer":"list"}`},
	{"100 binden fazla satır döndüren sorgular", `{"min_rows":100000,"answer":"list"}`},
}

func (s *AssistantService) plan(ctx context.Context, question string, now time.Time) (assistantPlan, error) {
	p, _, err := s.planVia(ctx, question, now, false)
	return p, err
}

// planVia turns the question into a query plan: the enabled large model (Enterprise) or the local model. localOnly: only the local model (warm-up).
// Which model planned is returned in llmUse; the guards below apply independently of the model.
func (s *AssistantService) planVia(ctx context.Context, question string, now time.Time, localOnly bool) (assistantPlan, llmUse, error) {
	p, _, use, err := s.planViaModel(ctx, question, now, localOnly, nil)
	return p, use, err
}

// planViaModel is planVia that also returns the plan exactly as the model wrote it (before the question guards): the plan check compares the two
// to tell "the model's plan was right" from "the plan was repaired". corrections (optional) are the specific omissions of an earlier plan; the
// model is asked once more with them named (planCheck re-ask).
func (s *AssistantService) planViaModel(ctx context.Context, question string, now time.Time, localOnly bool, corrections *planCorrection) (final, model assistantPlan, use llmUse, err error) {
	req := planRequest(question, now)
	if corrections != nil {
		req = corrections.apply(req)
	}
	callStarted := time.Now()
	resp, use, err := s.complete(ctx, req, localOnly)
	if err != nil {
		return assistantPlan{}, assistantPlan{}, use, err
	}
	if t, ok := ctx.Value(askTallyKey{}).(*askTally); ok && t != nil {
		t.add(resp.InputTokens, resp.OutputTokens, time.Since(callStarted).Milliseconds())
	}
	model, err = decodeAssistantPlan(resp.Text)
	if err != nil {
		return assistantPlan{}, assistantPlan{}, use, err
	}
	final = cloneAssistantPlan(model)
	guardAssistantPlan(&final, question, now)
	return final, model, use, nil
}

// planRequest is the model request that turns the question into a query plan (system prompt + example question/plan pairs + question, JSON schema).
func planRequest(question string, now time.Time) llm.Request {
	today := startOfDayIn(now)
	yesterday := today.AddDate(0, 0, -1)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	prevMonthEnd := monthStart.AddDate(0, 0, -1)
	prevMonth := time.Date(prevMonthEnd.Year(), prevMonthEnd.Month(), 1, 0, 0, 0, 0, now.Location())
	d := func(t time.Time) string { return t.Format("2006-01-02") }
	// The relative ranges come from the same function that guards the model's answer (questionRelativeRange): one definition of "last N units".
	yearFrom, yearTo, _ := questionRelativeRange("son 1 yil", now)
	monthFrom, monthTo, _ := questionRelativeRange("son 30 gun", now)
	system := fmt.Sprintf(assistantSystemPrompt, d(today), now.Weekday().String(), d(yesterday), d(yesterday), d(prevMonth), d(prevMonthEnd), d(monthStart), d(today),
		yearFrom, yearTo, monthFrom, monthTo)
	msgs := make([]llm.Message, 0, 2*len(assistantShots)+1)
	for _, sh := range assistantShots {
		msgs = append(msgs, llm.Message{Role: "user", Content: sh.q}, llm.Message{Role: "assistant", Content: sh.plan})
	}
	msgs = append(msgs, llm.Message{Role: "user", Content: question})
	return llm.Request{System: system, Messages: msgs, Temperature: 0, MaxTokens: 300, JSONSchema: assistantPlanSchema(), SchemaName: "query_plan"}
}

// decodeAssistantPlan decodes the model's JSON plan as written (no guards).
func decodeAssistantPlan(content string) (assistantPlan, error) {
	var p assistantPlan
	if err := json.Unmarshal([]byte(llm.ExtractJSON(content)), &p); err != nil {
		return assistantPlan{}, errLf("asistanın sorgu planı çözülemedi: %v", "the assistant query plan could not be decoded: %v", err)
	}
	return p, nil
}

// parseAssistantPlan decodes the model's JSON plan and applies the guards that come from the question.
func parseAssistantPlan(content, question string, now time.Time) (assistantPlan, error) {
	p, err := decodeAssistantPlan(content)
	if err != nil {
		return assistantPlan{}, err
	}
	guardAssistantPlan(&p, question, now)
	return p, nil
}

// guardAssistantPlan applies the deterministic question guards to a decoded plan (model independent).
func guardAssistantPlan(p *assistantPlan, question string, now time.Time) {
	if p.Answer == "" {
		p.Answer = "list"
	}
	p.Engines = questionEngines(p.Engines, question)
	p.Operations = questionOps(p.Operations, question)
	questionDatabases(p, question)
	if from, to, ok := questionTimeRange(question, now); ok {
		p.From, p.To = from, to
	} else if !questionMentionsTime(question) {
		// If there is no time in the question, a range the model made up is dropped (2.0.54 lab: 2026 -> today was added to the plan of "when was the first DROP DATABASE?",
		// the first event stayed in 2024).
		p.From, p.To = "", ""
	}
	// An SQL command written in the question but absent from the plan is added (the model sometimes skips the command; resolvePlan matches gaps with \s+).
	have := strings.ToUpper(strings.Join(p.SQLContains, " | "))
	for _, ph := range questionSQLPhrases(question) {
		if !strings.Contains(have, ph) {
			p.SQLContains = append(p.SQLContains, ph)
		}
	}
	applyQuestionHints(p, question)
	applyConceptHints(p, question)
	sqlToOps(p)
	narrowOpClasses(p, question)
	// An engine named in the question is a filter ("deletions made in mongodb in 2026": 2.0.55 lab, the plan came without an engine, SQL Server
	// deletions were counted; the plan of "how many couchbase events?" was empty). A name followed by "user/kullanıcı" ("POSTGRES user") or
	// a user in the plan is not counted as an engine.
	for _, e := range questionEngineMentions(question, p.Users) {
		if !containsStr(p.Engines, e) {
			p.Engines = append(p.Engines, e)
		}
	}
	// If the question has no "most / top" and the answer form is not "top", the grouping is the model's invention (2026-11-13 lab, small model:
	// group_by=program was added to the plan of "who last ran GRANT?", and the answer gave an unrequested "programs that produce the most events").
	g, strong := questionGroupBy(question)
	if g == "" && p.Answer != "top" {
		p.GroupBy = ""
	}
	if g != "" {
		if p.GroupBy == "" || strong {
			p.GroupBy = g
		}
		p.Answer = "top"
	}
	if p.GroupBy != "" && !slices.Contains(assistantGroupBys, p.GroupBy) {
		p.GroupBy = ""
	}
	if p.Answer == "top" && p.GroupBy == "" {
		p.GroupBy = "user"
	}
	// "Failed logins from a single client IP": a count grouped per client (fix120-c).
	if p.LoginFailed && p.GroupBy == "" {
		if dim := questionSingleDim(question); dim != "" {
			p.GroupBy, p.Answer = dim, "top"
		}
	}
}

// questionOps: of the operation types the model gave, only those whose name (verb or synonym) is in the question stay. 2.0.53 lab: EXEC was added to the plan of "most used programs
// in February 2026"; the answer counted only procedure calls.
func questionOps(ops []string, question string) []string {
	words := askWordRe.FindAllString(askFold(question), -1)
	has := func(prefixes []string) bool {
		for _, w := range words {
			for _, x := range prefixes {
				if strings.HasPrefix(w, x) {
					return true
				}
			}
		}
		return false
	}
	var out []string
	for _, o := range ops {
		for _, c := range askOpClasses {
			if c.key != strings.ToLower(strings.TrimSpace(o)) {
				continue
			}
			cand := append(append([]string{c.key}, c.words...), askOpSynonyms[c.key]...)
			for _, v := range c.verbs {
				cand = append(cand, strings.ToLower(v))
			}
			if has(cand) {
				out = append(out, o)
			}
		}
	}
	return out
}

// askOpSynonyms: word starts that name an operation type but are not in askOpClasses (folded).
var askOpSynonyms = map[string][]string{
	"dml":    {"degistir", "degisiklik", "modif", "write", "yazma"},
	"ddl":    {"sema", "schema", "yapisal"},
	"dcl":    {"yetki", "privilege", "permission", "izin"},
	"select": {"oku", "read"},
	"delete": {"sil", "delet"},
	"update": {"guncelle"},
	"insert": {"ekle", "insert"},
}

// questionMentionsTime: whether there is a time expression in the question (a digit, month name, day/week/month/year/hour, yesterday/today, range words). "last" on its
// own is not time (it asks for the last event).
func questionMentionsTime(q string) bool {
	f := askFold(q)
	if askTimeWordRe.MatchString(f) || regexp.MustCompile(`[0-9]`).MatchString(f) {
		return true
	}
	for _, w := range askWordRe.FindAllString(f, -1) {
		for name := range askMonths {
			if len(name) >= 4 && strings.HasPrefix(w, name) {
				return true
			}
		}
	}
	return false
}

var askTimeWordRe = regexp.MustCompile(`\b(gun\w*|hafta\w*|ay|aylar\w*|ayda|ayin|aylik|yil\w*|sene\w*|saat\w*|dakika\w*|sabah\w*|aksam\w*|gece\w*|dun\w*|bugun\w*|gecen|onceki|arasi\w*|itibaren|kadar|today|tonight|yesterday|days?|weeks?|weekly|months?|monthly|years?|yearly|hours?|minutes?|since|until|between|ago)\b`)

// questionDatabases: in the question, the object immediately followed by "database/db" is the database ("in the MASTER database": 2.0.55 lab, MASTER
// was also in the data as a table name; the model gave an object, the answer was 0).
func questionDatabases(p *assistantPlan, question string) {
	f := askFold(question)
	var keep []string
	for _, o := range p.Objects {
		re := `(?:^|[^a-z0-9_])` + regexp.QuoteMeta(askFold(o)) + `(?:['’][a-z]*)?\s+(?:veritaban|database|db\b)`
		if regexp.MustCompile(re).MatchString(f) {
			if !containsStr(p.Databases, o) {
				p.Databases = append(p.Databases, o)
			}
			continue
		}
		keep = append(keep, o)
	}
	p.Objects = keep
}

// askTokenBase: the part of the word before the first apostrophe ("ROOT's" -> "ROOT"); returns empty for a word consisting only of apostrophes (index 0 would panic).
func askTokenBase(t string) string {
	if f := strings.FieldsFunc(t, func(r rune) bool { return r == '\'' || r == '’' }); len(f) > 0 {
		return f[0]
	}
	return ""
}

// questionEngineMentions: names that appear in the question as an engine (not followed by a user word, not among the users in the plan).
func questionEngineMentions(question string, users []string) []string {
	toks := askUserTokRe.FindAllString(question, -1)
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
		if strings.HasPrefix(next, "kullanici") || strings.HasPrefix(next, "user") || strings.HasPrefix(next, "hesab") {
			continue
		}
		skip := false
		for _, u := range users {
			if strings.EqualFold(u, base) {
				skip = true
			}
		}
		if skip {
			continue
		}
		for _, e := range assistantEngines {
			if regexp.MustCompile(`^(?:`+strings.TrimPrefix(askEngineRE[e], "(?i)")+`)`).MatchString(strings.ToLower(base)) && !containsStr(out, e) {
				out = append(out, e)
			}
		}
	}
	return out
}

// planIsEmpty: there is no filter in the plan (time included).
func planIsEmpty(p assistantPlan) bool {
	return len(p.Users)+len(p.Databases)+len(p.Objects)+len(p.Servers)+len(p.Clients)+len(p.Engines)+len(p.Operations)+len(p.SQLContains) == 0 &&
		p.From == "" && p.To == "" && !p.FailedOnly && !p.ViolationsOnly && !p.hasConcepts()
}

// questionEngines: of the engines the model gave, only those named in the question stay. 2.0.53 lab: an engine was added to the plan of "which servers receive the most events?"
// and the largest server (Couchbase, 18 M events) dropped out of the answer.
func questionEngines(engines []string, question string) []string {
	var out []string
	for _, e := range engines {
		if re := askEngineRE[strings.ToUpper(strings.TrimSpace(e))]; re != "" && regexp.MustCompile(re).MatchString(question) {
			out = append(out, e)
		}
	}
	return out
}

func startOfDayIn(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func parsePlanTime(v string, loc *time.Location) (time.Time, bool) {
	v = strings.TrimSpace(v)
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, v, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// General words are not names; the model sometimes puts the question as it is into the name field ("users who read the salary table").
var assistantGenericWords = map[string]bool{
	"kullanici": true, "kullanicilar": true, "kullanicisi": true, "kullanicisinin": true, "kullanicinin": true, "user": true, "users": true,
	"kim": true, "kimler": true, "who": true, "table": true, "tables": true, "tablo": true, "tablolar": true, "tablolara": true, "tablosu": true,
	"tablosunu": true, "tablosundaki": true, "tablolari": true, "collection": true, "koleksiyon": true, "veritabani": true, "database": true,
	"sunucu": true, "server": true, "istemci": true, "client": true,
}

// cleanName: drops the apostrophe suffix at the end of a name and qualifiers such as "user / table"; returns empty if the name consists only of general words.
func cleanName(v string) string {
	v = strings.TrimSpace(v)
	if i := strings.IndexAny(v, "'’"); i > 0 {
		v = v[:i]
	}
	words := strings.Fields(v)
	for len(words) > 0 && assistantGenericWords[askFold(words[len(words)-1])] {
		words = words[:len(words)-1]
	}
	kept := 0
	for _, w := range words {
		if !assistantGenericWords[askFold(w)] {
			kept++
		}
	}
	// A "name" with many words that contains a general word is most likely the question itself.
	if kept == 0 || (len(words) > 2 && kept < len(words)) {
		return ""
	}
	return strings.Join(words, " ")
}

func cleanPlanNames(in []string, max int) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if c := cleanName(v); c != "" {
			out = append(out, c)
		}
	}
	return cleanList(out, max)
}

func cleanList(in []string, max int) []string {
	out := []string{}
	for _, s := range in {
		s = strings.Trim(strings.TrimSpace(s), `"'`)
		if s != "" && len([]rune(s)) <= 200 {
			out = append(out, s)
		}
	}
	out = uniqStrings(out)
	if len(out) > max {
		out = out[:max]
	}
	return out
}

// matchNames: matches a name in the plan with the real values. First exact (Turkish letters folded, including DOMAIN\name), otherwise containing (at least 3 letters).
func matchNames(name string, vocab []string) []string {
	f := askFold(name)
	var exact, partial []string
	for _, v := range vocab {
		for _, k := range askNameKeys(v) {
			if k == f {
				exact = append(exact, v)
				break
			}
			if len([]rune(f)) >= 3 && strings.Contains(k, f) {
				partial = append(partial, v)
				break
			}
		}
	}
	if len(exact) > 0 {
		return uniqStrings(exact)
	}
	partial = uniqStrings(partial)
	if len(partial) > 10 {
		partial = partial[:10]
	}
	return partial
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

// resolvePlan matches the model's plan with real names and turns it into filters.
func resolvePlan(raw assistantPlan, v askVocab, loc *time.Location) askPlan {
	plan := askPlan{Filters: []askFilter{}, Unknown: []askUnknown{}, NoData: v.MaxTime.IsZero() || v.MaxTime.Year() < 1971, GroupBy: raw.GroupBy}
	add := func(f askFilter) { plan.Filters = append(plan.Filters, f) }
	join := func(x []string) Loc { return L(strings.Join(x, ", "), strings.Join(x, ", ")) }

	// Zaman
	if from, ok := parsePlanTime(raw.From, loc); ok {
		to, ok2 := parsePlanTime(raw.To, loc)
		if ok2 && len(strings.TrimSpace(raw.To)) == len("2006-01-02") {
			to = to.AddDate(0, 0, 1) // an end given as a day is inclusive ("March 2026" -> including 31 March)
		}
		if !ok2 || !to.After(from) {
			to = time.Now().In(loc)
		}
		// Same as the report's range: both ends truncated to the second are included ("Open in report" truncates to the second in the UI, the report filters with <=).
		from, to = from.Truncate(time.Second), to.Truncate(time.Second)
		lbl := from.Format("2006-01-02 15:04") + " – " + to.Format("2006-01-02 15:04")
		zone := " " + loc.String()
		add(askFilter{Key: "time", Kind: "time", Label: L(humantime.DateTime(from, "tr")+" – "+humantime.DateTime(to, "tr")+zone, humantime.DateTime(from, "en")+" – "+humantime.DateTime(to, "en")+zone), Value: lbl, cond: "sql_timestamp >= ? AND sql_timestamp <= ?", args: []any{from.UTC(), to.UTC()}, from: from, to: to})
		if !plan.NoData && (from.After(v.MaxTime) || to.Before(v.MinTime)) {
			plan.Unknown = append(plan.Unknown, askUnknown{Kind: "time", Text: lbl, Suggestions: []string{v.MinTime.In(loc).Format("2006-01-02") + " – " + v.MaxTime.In(loc).Format("2006-01-02")}})
		}
	}
	// A name given as a user is not also searched as an object ("which tables did ROOT access most?": when the user was added from the question ROOT stayed as an
	// object too and was searched in the SQL text; 27 events instead of 9,060).
	if len(raw.Users) > 0 {
		var keep []string
		for _, o := range raw.Objects {
			dup := false
			for _, u := range raw.Users {
				if strings.EqualFold(strings.TrimSpace(o), strings.TrimSpace(u)) {
					dup = true
				}
			}
			if !dup {
				keep = append(keep, o)
			}
		}
		raw.Objects = keep
	}
	// The model may take a user name for a table ("which tables did ROOT access most": 2.0.38 lab, "ROOT" was searched in the SQL text, 26.9 s).
	// An "object" that is not among the tables in the data but matches a user name exactly is moved to the user filter.
	if len(raw.Users) == 0 {
		var keep []string
		for _, o := range cleanPlanNames(raw.Objects, 8) {
			if len(exactNames(o, v.Objects)) == 0 && len(exactNames(o, v.Users)) > 0 {
				raw.Users = append(raw.Users, o)
				continue
			}
			keep = append(keep, o)
		}
		raw.Objects = keep
	}
	// A user name taken for a server or client ("how many queries did ROOT run in 2026?": 2.0.54 lab, ROOT became a server filter, 0 events): a value that is not
	// an IP, not among the server/client names in the data but matches a user name exactly is moved to the user filter.
	if len(raw.Users) == 0 {
		hosts := append(append(append([]string{}, v.Servers...), v.Clients...), v.Hosts...)
		move := func(vals []string) []string {
			var keep []string
			for _, x := range vals {
				if net.ParseIP(strings.TrimSpace(x)) == nil && len(exactNames(x, hosts)) == 0 && len(exactNames(x, v.Users)) > 0 {
					raw.Users = append(raw.Users, x)
					continue
				}
				keep = append(keep, x)
			}
			return keep
		}
		raw.Servers, raw.Clients = move(raw.Servers), move(raw.Clients)
	}
	// The same for a database name ("how many events in the MASTER database in January 2025?": 2.0.52 lab, MASTER was searched in the SQL text, 0 events).
	if len(raw.Databases) == 0 {
		var keep []string
		for _, o := range raw.Objects {
			if len(exactNames(o, v.Objects)) == 0 && len(exactNames(o, v.Databases)) > 0 {
				raw.Databases = append(raw.Databases, o)
				continue
			}
			keep = append(keep, o)
		}
		raw.Objects = keep
	}
	// User
	var users []string
	for _, u := range cleanPlanNames(raw.Users, 8) {
		if m := matchNames(u, v.Users); len(m) > 0 {
			users = append(users, m...)
			continue
		}
		plan.Unknown = append(plan.Unknown, askUnknown{Kind: "user", Text: u, Suggestions: askSuggest(u, v.Users)})
		users = append(users, u)
	}
	if len(users) > 0 {
		users = uniqStrings(users)
		add(askFilter{Key: "user", Kind: "user", Label: join(users), Value: strings.Join(users, ","), cond: "lower(db_user) IN ?", args: []any{lowerAll(users)}})
	}
	// Database
	var dbs []string
	for _, d := range cleanPlanNames(raw.Databases, 8) {
		if m := matchNames(d, v.Databases); len(m) > 0 {
			dbs = append(dbs, m...)
			continue
		}
		plan.Unknown = append(plan.Unknown, askUnknown{Kind: "database", Text: d, Suggestions: askSuggest(d, v.Databases)})
		dbs = append(dbs, d)
	}
	if len(dbs) > 0 {
		dbs = uniqStrings(dbs)
		add(askFilter{Key: "database", Kind: "database", Label: join(dbs), Value: strings.Join(dbs, ","), cond: "lower(db_name) IN ?", args: []any{lowerAll(dbs)}})
	}
	// Table/object: from the object column if in the object dictionary, otherwise from the SQL text (the object column is not filled in every source).
	var objs, objText []string
	for _, o := range cleanPlanNames(raw.Objects, 8) {
		f := askFold(o)
		var hit []string
		for _, ov := range v.Objects {
			k := askFold(ov)
			short := k
			if j := strings.LastIndex(k, "."); j >= 0 {
				short = k[j+1:]
			}
			if k == f || short == f {
				hit = append(hit, ov)
			}
		}
		if len(hit) > 0 {
			objs = append(objs, hit...)
		} else {
			objText = append(objText, o)
		}
	}
	if len(objs) > 0 {
		objs = uniqStrings(objs)
		add(askFilter{Key: "object", Kind: "object", Label: join(objs), Value: strings.Join(objs, ","),
			cond: "hasAny(arrayMap(x -> lower(trimBoth(x)), splitByChar(',', objects)), ?)", args: []any{lowerAll(objs)}})
	}
	for i, o := range objText {
		// The model may add Turkish letters ("maas" -> "maaş"); names in SQL are mostly ASCII: both forms are searched.
		// The same rule as the report's text filter (case + Turkish i insensitive; report_fold.go).
		cond, args := containsCond("sql_query", o)
		if f := askFold(o); f != strings.ToLower(o) {
			c2, a2 := containsCond("sql_query", f)
			cond, args = "("+cond+" OR "+c2+")", append(args, a2...)
		}
		add(askFilter{Key: fmt.Sprintf("objtext%d", i), Kind: "object", Label: Lf("SQL'de geçen: %s", "in the SQL: %s", o), Value: o, cond: cond, args: args})
	}
	// Server and client: IP or host name
	hostCond := func(ipCol, hostCol string, vals []string) (string, []any) {
		var ips, hosts []string
		for _, x := range vals {
			if net.ParseIP(x) != nil {
				ips = append(ips, x)
			} else {
				hosts = append(hosts, strings.ToLower(x))
			}
		}
		// Only the given form is searched: when [""] was put instead of an empty list, "lower(name) IN ('')" also took all rows with an empty name (2.0.52 lab:
		// "DDL on server 192.0.2.171" said 863, the report 858; other servers entered the "most" list).
		switch {
		case len(hosts) == 0:
			return ipCol + " IN ?", []any{ips}
		case len(ips) == 0:
			return "lower(" + hostCol + ") IN ?", []any{hosts}
		}
		return "(" + ipCol + " IN ? OR lower(" + hostCol + ") IN ?)", []any{ips, hosts}
	}
	if servers := cleanList(raw.Servers, 8); len(servers) > 0 {
		c, a := hostCond("server_ip", "server_hostname", servers)
		add(askFilter{Key: "server", Kind: "server", Label: join(servers), Value: strings.Join(servers, ","), cond: c, args: a})
	}
	if clients := cleanList(raw.Clients, 8); len(clients) > 0 {
		c, a := hostCond("client_ip", "client_hostname", clients)
		add(askFilter{Key: "client", Kind: "client", Label: join(clients), Value: strings.Join(clients, ","), cond: c, args: a})
	}
	// Motor
	var engines []string
	for _, e := range cleanList(raw.Engines, 8) {
		e = strings.ToUpper(e)
		if !containsStr(assistantEngines, e) {
			continue
		}
		// "POSTGRES user": the engine name is actually part of the user name; no engine filter.
		clash := false
		for _, u := range users {
			fu := askFold(u)
			if len(fu) >= 4 && strings.HasPrefix(strings.ToLower(e), fu) || strings.HasPrefix(fu, strings.ToLower(e)) {
				clash = true
			}
		}
		if !clash {
			engines = append(engines, e)
		}
	}
	if len(engines) > 0 {
		add(askFilter{Key: "engine", Kind: "engine", Label: join(engines), Value: strings.Join(engines, ","), cond: engineExpr + " IN ?", args: []any{engines}})
	}
	// Operation type
	var verbs []string
	var opLabelsTR, opLabelsEN []string
	for _, o := range cleanList(raw.Operations, 8) {
		for _, c := range askOpClasses {
			if c.key == strings.ToLower(o) {
				verbs = append(verbs, c.verbs...)
				opLabelsTR, opLabelsEN = append(opLabelsTR, c.label.TR), append(opLabelsEN, c.label.EN)
			}
		}
	}
	if len(verbs) > 0 {
		verbs = uniqStrings(verbs)
		c, a, tc, ta := askOpConds(verbs)
		fc, fa := askOpFactsCond(verbs)
		ec, ea, re, _ := askOpFactsExact(verbs)
		add(askFilter{Key: "op", Kind: "op", Label: L(strings.Join(opLabelsTR, ", "), strings.Join(opLabelsEN, ", ")), Value: strings.Join(verbs, ","), cond: c, args: a, tplCond: tc, tplArgs: ta,
			factsCond: fc, factsArgs: fa, factsExact: ec, factsExactArgs: ea, opVerbRE: re})
	}
	// A specific SQL statement: any whitespace between words ("DROP   DATABASE").
	for i, p := range cleanList(raw.SQLContains, 6) {
		words := strings.Fields(p)
		for k := range words {
			words[k] = regexp.QuoteMeta(words[k])
		}
		if len(words) == 0 {
			continue
		}
		// Word boundary: so that "GRANT" does not match inside "...GRANTED..." or another name (2.0.32 lab: 15,813 false hits).
		re := strings.Join(words, `\s+`)
		if isWordByte(p[0]) {
			re = `\b` + re
		}
		if isWordByte(p[len(p)-1]) {
			re += `\b`
		}
		// If the statement starts with a command verb ("DROP TABLE") the row's verb must also start with that verb: a CREATE
		// PROCEDURE that has DROP TABLE in its body does not drop a table at that moment (2.0.37 lab: 71 of the 200 events of "when did ROOT drop table" were CREATE PROCEDURE). Rows with an empty verb
		// (the source does not give a verb) are counted by text.
		cond, cargs := "match(sql_query, ?)", []any{ciRegex(re)}
		if fw := strings.ToUpper(words[0]); askVerbClass[fw] != "" {
			cond = "(match(sql_query, ?) AND (trimBoth(toString(verb)) = '' OR match(upper(toString(verb)), ?)))"
			cargs = append(cargs, `^\s*`+fw+`\b`)
		}
		// Cheap pre-filter: every word must be in the text (same as the report's sql_query filter; regexLiteralWords).
		for _, w := range regexLiteralWords(`(?i)` + re) {
			if _, _, ok := termVariants(w); !ok {
				continue
			}
			c, a := containsCond("sql_query", w)
			cond, cargs = c+" AND "+cond, append(append([]any{}, a...), cargs...)
		}
		cond = "(" + cond + ")"
		add(askFilter{Key: fmt.Sprintf("sql%d", i), Kind: "sql", Label: L(strings.ToUpper(p), strings.ToUpper(p)), Value: p, cond: cond, args: cargs})
	}
	// "Failed" is the report's definition (failedSucceededRE; 2.0.53 lab: the 6 PARTIAL rows in the locked archive were not in the answer, 578,176 / 578,182).
	if raw.FailedOnly {
		add(askFilter{Key: "status", Kind: "status", Label: L("başarısız", "failed"), Value: "failed", cond: "(match(toString(succeeded), ?) OR request_type = 'EXCEPTION')", args: []any{failedSucceededRE}})
	}
	if raw.ViolationsOnly {
		add(askFilter{Key: "violation", Kind: "status", Label: L("politika ihlali", "policy violation"), Value: "POLICY_VIOLATION", cond: "request_type = 'POLICY_VIOLATION'"})
	}
	return plan
}

func (s *AssistantService) firstEvent(ctx context.Context, from string, args []any) *AskEvent {
	row := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT sql_timestamp, db_user, client_ip, `+assetExpr+`, `+engineExpr+`, db_name, verb, request_type, substring(sql_query, 1, 1000)
		FROM `+from+` ORDER BY sql_timestamp ASC LIMIT 1 SETTINGS max_execution_time = 120, do_not_merge_across_partitions_select_final = 1`, args...)
	var e AskEvent
	if err := row.Scan(&e.Time, &e.User, &e.ClientIP, &e.Asset, &e.Engine, &e.Database, &e.Verb, &e.RequestType, &e.SQL); err != nil {
		return nil
	}
	e.Time = e.Time.UTC()
	return &e
}

// answerText summarises the result in a single sentence (template; two languages).
var askGroupLabels = map[string]Loc{
	"user": L("kullanıcılar", "users"), "database": L("veritabanları", "databases"), "object": L("tablolar/nesneler", "tables/objects"),
	"server": L("sunucular", "servers"), "client": L("istemciler", "clients"), "program": L("programlar", "programs"), "operation": L("işlem türleri", "operation types"),
}

func answerText(res askResult, loc *time.Location) Loc {
	tf := func(t time.Time, en bool) string {
		if en {
			return humantime.DateTime(t.In(loc), "en")
		}
		return humantime.DateTime(t.In(loc), "tr")
	}
	desc := func(e AskEvent, en bool) string {
		parts := []string{}
		for _, p := range []string{e.User, e.Database, e.Asset} {
			if strings.TrimSpace(p) != "" {
				parts = append(parts, p)
			}
		}
		verb := strings.ToUpper(strings.TrimSpace(e.Verb))
		if verb != "" {
			parts = append(parts, verb)
		}
		return tf(e.Time, en) + " (" + strings.Join(parts, ", ") + ")"
	}
	if res.Total == 0 && res.Plan.NoData {
		return L("Henüz kayıtlı etkinlik yok: veritabanı logları gelmeye başlayınca bu soruyu yeniden sorun.",
			"No database activity has been recorded yet: ask again once logs start arriving.")
	}
	if res.Total == 0 {
		tr, en := "Bu süzgeçlerle eşleşen olay yok.", "No event matches these filters."
		for _, u := range res.Plan.Unknown {
			if len(u.Suggestions) > 0 {
				tr += fmt.Sprintf(" “%s” bulunamadı; en yakınlar: %s.", u.Text, strings.Join(u.Suggestions, ", "))
				en += fmt.Sprintf(" “%s” was not found; closest: %s.", u.Text, strings.Join(u.Suggestions, ", "))
			} else if u.Kind != "time" {
				tr += fmt.Sprintf(" “%s” bulunamadı.", u.Text)
				en += fmt.Sprintf(" “%s” was not found.", u.Text)
			}
		}
		return L(tr, en)
	}
	n := res.Total
	switch res.Intent {
	case "top":
		if len(res.ByGroup) > 0 {
			dim := askGroupLabels[res.GroupBy]
			var tr, en []string
			for i, b := range res.ByGroup {
				if i == 3 {
					break
				}
				tr, en = append(tr, fmt.Sprintf("%s (%s)", b.Key, nTR(int64(b.Count)))), append(en, fmt.Sprintf("%s (%s)", b.Key, nEN(int64(b.Count))))
			}
			return L(fmt.Sprintf("En çok olay üreten %s: %s. Toplam %s olay.", dim.TR, strings.Join(tr, ", "), nTR(int64(n))),
				fmt.Sprintf("Most active %s: %s. %s in total.", dim.EN, strings.Join(en, ", "), enCount(n, "event", "events")))
		}
	case "count":
		tr, en := fmt.Sprintf("Toplam %s olay.", nTR(int64(n))), fmt.Sprintf("%s in total.", enCount(n, "event", "events"))
		if len(res.ByUser) > 1 {
			for _, b := range res.ByUser { // rows with an empty name (user not recorded) are not written as "most"
				if strings.TrimSpace(b.Key) != "" {
					tr += fmt.Sprintf(" En çok: %s (%s).", b.Key, nTR(int64(b.Count)))
					en += fmt.Sprintf(" Most: %s (%s).", b.Key, nEN(int64(b.Count)))
					break
				}
			}
		}
		return L(tr, en)
	case "first":
		if res.First != nil {
			return L(fmt.Sprintf("İlk kez %s. Toplam %s olay.", desc(*res.First, false), nTR(int64(n))), fmt.Sprintf("First at %s. %s in total.", desc(*res.First, true), enCount(n, "event", "events")))
		}
	case "last":
		if len(res.Events) > 0 {
			return L(fmt.Sprintf("En son %s. Toplam %s olay.", desc(res.Events[0], false), nTR(int64(n))), fmt.Sprintf("Last at %s. %s in total.", desc(res.Events[0], true), enCount(n, "event", "events")))
		}
	}
	if n <= 5 && uint64(len(res.Events)) == n {
		var tr, en []string
		for i := len(res.Events) - 1; i >= 0; i-- {
			tr, en = append(tr, desc(res.Events[i], false)), append(en, desc(res.Events[i], true))
		}
		return L(fmt.Sprintf("%d olay: %s.", n, strings.Join(tr, "; ")), fmt.Sprintf("%s: %s.", enCount(n, "event", "events"), strings.Join(en, "; ")))
	}
	if len(res.Events) > 0 {
		first := res.First
		if first == nil {
			first = &res.Events[len(res.Events)-1]
		}
		return L(fmt.Sprintf("%s olay; ilk %s, son %s.", nTR(int64(n)), desc(*first, false), desc(res.Events[0], false)),
			fmt.Sprintf("%s; first %s, last %s.", enCount(n, "event", "events"), desc(*first, true), desc(res.Events[0], true)))
	}
	return L(fmt.Sprintf("Toplam %s olay.", nTR(int64(n))), fmt.Sprintf("%s in total.", enCount(n, "event", "events")))
}

// exactNames: the exact counterparts of the name in the data (Turkish letters folded, including DOMAIN\name and "name (description)" forms).
func exactNames(name string, vocab []string) []string {
	f := askFold(name)
	var out []string
	for _, v := range vocab {
		for _, k := range askNameKeys(v) {
			if k == f {
				out = append(out, v)
				break
			}
		}
	}
	return out
}

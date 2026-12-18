// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// Plan check (2.0.140, lab round 7 F5). The planner model returns a structured plan; a weaker (local) model can leave out a filter the question
// states ("son 1 yilda kac SELECT" came back without the operation and was answered with ALL SQL activity). The product rule: the assistant never
// shows a number for a question it did not answer. This check is model independent and deterministic:
//
//  1. what the question itself names (operation verbs in TR + EN with their inflections, users and databases that exist in the dictionary, an explicit
//     time range) is compared with the plan;
//  2. an omission that has exactly one repair is repaired (the filter is added exactly as a correct plan carries it); a plan filter the question does
//     not support is dropped when the question names the right one;
//  3. what cannot be repaired unambiguously goes back to the model ONCE with the omission named (planCorrection); if the second plan is still
//     inconsistent the question is refused (refusedAnswer): no count, the matching report with the filters that WERE understood is offered.
//
// The path taken (model | repaired | rejected | rule) is returned in the answer metadata (AskPlanCheck) for the golden runner and the audit.

// AskPlanCheck is the answer metadata of the plan check.
type AskPlanCheck struct {
	// Path: model (the model's plan already carried everything the question names), repaired (the check added/dropped/replaced filters),
	// rejected (no reliable query could be built: no count is shown), rule (no model answered; the plan came from the question's own keywords).
	Path string `json:"path"`
	// Repairs: what the check changed against the model's plan (kind: operation | user | database | time; action: added | removed | replaced).
	Repairs []AskPlanRepair `json:"repairs,omitempty"`
	// Reasked: the model was asked once more with the omission named.
	Reasked bool `json:"reasked,omitempty"`
	// Problems: for rejected, the kinds that stayed inconsistent (user | database | time).
	Problems []string `json:"problems,omitempty"`
}

// AskPlanRepair is one change of the check against the model's plan.
type AskPlanRepair struct {
	Kind   string `json:"kind"`
	Action string `json:"action"`
	Value  string `json:"value"`
}

// planProblem is an inconsistency without an unambiguous repair.
type planProblem struct {
	Kind   string // user | database | time
	Values []string
	TR, EN string // plain-language reason (for the refusal text)
	Note   string // English note to the model (re-ask)
}

// planCorrection is the one corrective re-ask: the earlier plan and the specific omissions, appended to the normal planner request.
type planCorrection struct {
	prev  assistantPlan
	notes []string
}

func (c *planCorrection) apply(req llm.Request) llm.Request {
	prev, _ := json.Marshal(c.prev)
	msgs := append([]llm.Message{}, req.Messages...)
	msgs = append(msgs, llm.Message{Role: "assistant", Content: string(prev)},
		llm.Message{Role: "user", Content: "That plan does not match the question: " + strings.Join(c.notes, " ") + " Return the corrected plan for the same question; use only what the question states."})
	req.Messages = msgs
	return req
}

func cloneAssistantPlan(p assistantPlan) assistantPlan {
	c := p
	c.Users, c.Databases, c.Objects = slices.Clone(p.Users), slices.Clone(p.Databases), slices.Clone(p.Objects)
	c.Servers, c.Clients, c.Engines = slices.Clone(p.Servers), slices.Clone(p.Clients), slices.Clone(p.Engines)
	c.Operations, c.SQLContains, c.Sensitive = slices.Clone(p.Operations), slices.Clone(p.SQLContains), slices.Clone(p.Sensitive)
	return c
}

// ---- what the question names ----

// namedOpsOf returns the operations the (folded) question names explicitly (askOpHintRe: verbs, inflections, class words).
func namedOpsOf(f string) []string {
	var out []string
	for _, h := range askOpHintRe {
		if h.re.MatchString(f) && !slices.Contains(out, h.op) {
			out = append(out, h.op)
		}
	}
	return out
}

// questionNamedOps: every operation the question names: the explicit verbs plus a lone DDL verb ("DROP komutlari"; "drop table" is a SQL phrase).
func questionNamedOps(q string) []string {
	f := askFold(q)
	out := namedOpsOf(f)
	rest := askSQLPhraseRe.ReplaceAllString(f, " ")
	for _, m := range askLoneDDLRe.FindAllStringSubmatch(rest, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// opCovered: the plan already filters on the operation (itself, its class, or a SQL phrase that starts with it).
func opCovered(p assistantPlan, op string) bool {
	has := func(x string) bool {
		for _, o := range p.Operations {
			if strings.EqualFold(strings.TrimSpace(o), x) {
				return true
			}
		}
		return false
	}
	if has(op) {
		return true
	}
	for _, c := range askOpClasses {
		if (c.key == "dml" || c.key == "ddl" || c.key == "dcl") && has(c.key) {
			for _, v := range c.verbs {
				if strings.EqualFold(v, op) {
					return true
				}
			}
		}
	}
	for _, ph := range p.SQLContains {
		if w := strings.Fields(strings.ToLower(ph)); len(w) > 0 && w[0] == op {
			return true
		}
	}
	return false
}

var askNameSplitRe = regexp.MustCompile(`[^a-z0-9]+`)

// nameInQuestion: a plan name (user, database) is supported by the question text: one of its tokens starts a word of the question, or a word of the
// question is within two edits of it (the model may fix a typo). Names with a domain (CORP\ahmet) and dotted forms are split into tokens.
func nameInQuestion(name, q string) bool {
	fq := askFold(q)
	words := askNameSplitRe.Split(fq, -1)
	for _, tok := range askNameSplitRe.Split(askFold(name), -1) {
		if tok == "" {
			continue
		}
		for _, w := range words {
			if w == "" {
				continue
			}
			if len(tok) < 2 { // one-letter user names ("A"): a whole word of the question
				if w == tok {
					return true
				}
				continue
			}
			if strings.HasPrefix(w, tok) || (len(tok) >= 5 && strings.HasPrefix(tok, w) && len(w) >= 5) {
				return true
			}
			if len(tok) >= 4 && len(w) >= 4 && editDistanceAtMost(tok, w, 2) {
				return true
			}
		}
	}
	return false
}

// editDistanceAtMost reports whether a and b are within max edits (Levenshtein; short strings only).
func editDistanceAtMost(a, b string, max int) bool {
	ra, rb := []rune(a), []rune(b)
	if d := len(ra) - len(rb); d > max || -d > max {
		return false
	}
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			c := 1
			if ra[i-1] == rb[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev = cur
	}
	return prev[len(rb)] <= max
}

// askObjectWordRe: "<name> tablosunu / tablosuna / tablosundaki ..." (Turkish singular possessive forms) and "<name> table" (English). Plural forms
// ("tablolar", "tables") ask about many tables and name none.
var askObjectWordRe = regexp.MustCompile(`(?:^|[^a-z0-9_.])([a-z][a-z0-9_.]*)(?:'[a-z]*)?\s+(?:tablosu\w*|table)\b`)
var askObjectStop = map[string]bool{
	"bir": true, "bu": true, "su": true, "o": true, "her": true, "tum": true, "butun": true, "hangi": true, "hangisi": true, "ilgili": true, "ayni": true, "baska": true,
	"diger": true, "hassas": true, "kritik": true, "ilk": true, "son": true, "yeni": true, "eski": true, "ayrica": true, "ve": true, "veya": true, "ile": true,
	"the": true, "a": true, "an": true, "any": true, "each": true, "every": true, "this": true, "that": true, "same": true, "other": true, "another": true,
	"one": true, "sensitive": true, "which": true, "what": true, "new": true, "old": true, "target": true, "source": true, "temp": true, "temporary": true, "in": true, "on": true, "of": true,
}

// askSQLVerbWord: SQL verbs that stand before "table" ("drop table") without naming one.
var askSQLVerbWord = map[string]bool{"drop": true, "create": true, "alter": true, "truncate": true, "rename": true, "lock": true, "unlock": true, "from": true, "into": true, "join": true}

// questionObjectNames: a table the question names ("maas tablosunu okuyan kullanicilar", "who read the salary table").
func questionObjectNames(q string) []string {
	f := askFold(q)
	var out []string
	for _, m := range askObjectWordRe.FindAllStringSubmatch(f, -1) {
		n := strings.Trim(m[1], ".")
		if len(n) < 2 || askObjectStop[n] || askVerbClass[strings.ToUpper(n)] != "" || askSQLVerbWord[n] || askCommonWords[n] || assistantGenericWords[n] || askMonths[n] != 0 {
			continue
		}
		if !containsStr(out, n) {
			out = append(out, n)
		}
	}
	return out
}

var askDBWordRe = regexp.MustCompile(`(?:^|[^a-z0-9_])([a-z0-9_.-]+)(?:'[a-z]*)?\s+(?:veritaban\w*|database\w*|db)\b`)
var askDBAfterRe = regexp.MustCompile(`\b(?:database|db|veritabani|veritabanı)\s+(?:named\s+|called\s+|adli\s+)?([a-z0-9_.-]+)`)

// questionDatabaseNames: databases of the dictionary the question names right next to a "database / veritabani" word.
func questionDatabaseNames(q string, vocab []string) []string {
	f := askFold(q)
	known := map[string]string{}
	for _, d := range vocab {
		known[askFold(d)] = d
	}
	var out []string
	add := func(tok string) {
		if d, ok := known[strings.Trim(tok, ".-")]; ok && !askCommonWords[strings.Trim(tok, ".-")] && !containsStr(out, d) {
			out = append(out, d)
		}
	}
	for _, m := range askDBWordRe.FindAllStringSubmatch(f, -1) {
		add(m[1])
	}
	for _, m := range askDBAfterRe.FindAllStringSubmatch(f, -1) {
		add(m[1])
	}
	return out
}

// askExplicitTimeRe: an explicit time statement (year, ISO or dotted date, "son N <unit>", "N <unit> icinde"). Not just any digit.
func questionStatesTime(q string) bool {
	f := askFold(q)
	return askYearRe.MatchString(f) || askISODayRe.MatchString(f) || askTRDayRe.MatchString(f) || askRelLeadRe.MatchString(f) || askRelTailRe.MatchString(f)
}

// ---- the check ----

// reconcilePlan compares the guarded plan with what the question itself names, repairs what has exactly one repair (mutates p) and returns the
// inconsistencies that have none. v is the data dictionary (users and databases that exist).
func reconcilePlan(p *assistantPlan, q string, v askVocab, now time.Time) []planProblem {
	var problems []planProblem

	// Operations: a named operation the plan does not filter on is added exactly as a correct plan carries it.
	for _, op := range questionNamedOps(q) {
		if !opCovered(*p, op) {
			p.Operations = append(p.Operations, op)
		}
	}

	// Users: the question names a user of the dictionary -> that user. A plan user the question does not support is dropped when the question names
	// the right one; when nothing in the question supports it, it is an inconsistency without a repair.
	named := questionUsers(q, v.Users)
	problems = append(problems, reconcileNames("user", &p.Users, named, q,
		L("kullanıcı", "user"))...)

	// Databases: the same.
	namedDB := questionDatabaseNames(q, v.Databases)
	problems = append(problems, reconcileNames("database", &p.Databases, namedDB, q, L("veritabanı", "database"))...)

	// Tables: a table the question names while the plan carries none is added as written (resolvePlan matches the dictionary, else searches the SQL).
	if len(cleanPlanNames(p.Objects, 8)) == 0 {
		if names := questionObjectNames(q); len(names) > 0 {
			p.Objects = append(p.Objects[:0:0], names...)
		}
	}

	// Time: the guards already replaced the model's range with the question's own; an explicit statement the guards could not turn into a range is
	// not answered with the default window.
	if questionStatesTime(q) && strings.TrimSpace(p.From) == "" {
		problems = append(problems, planProblem{Kind: "time", Values: []string{q},
			TR: "soruda bir zaman aralığı var ama aralığı çıkaramadım", EN: "the question states a time range but I could not read it",
			Note: "The question states a time range but your plan has no from/to; give both (YYYY-MM-DD, inclusive)."})
	}
	return problems
}

// reconcileNames handles one name dimension (user | database).
func reconcileNames(kind string, plan *[]string, named []string, q string, label Loc) []planProblem {
	cleaned := cleanPlanNames(*plan, 8)
	if len(cleaned) == 0 {
		if len(named) > 0 {
			*plan = slices.Clone(named)
		}
		return nil
	}
	var supported, unsupported []string
	for _, n := range cleaned {
		if nameInQuestion(n, q) || containsFold(named, n) {
			supported = append(supported, n)
		} else {
			unsupported = append(unsupported, n)
		}
	}
	final := slices.Clone(supported)
	for _, n := range named {
		if !containsFold(final, n) {
			final = append(final, n)
		}
	}
	if len(final) == 0 {
		return []planProblem{{Kind: kind, Values: unsupported,
			TR:   fmt.Sprintf("plandaki %s “%s” soruda geçmiyor", label.TR, strings.Join(unsupported, ", ")),
			EN:   fmt.Sprintf("the %s “%s” in the plan is not in the question", label.EN, strings.Join(unsupported, ", ")),
			Note: fmt.Sprintf("Your plan filters on %s %q but the question does not name it; leave the %s out unless the question names one.", kind, strings.Join(unsupported, ", "), kind)}}
	}
	*plan = final
	return nil
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(s)) {
			return true
		}
	}
	return false
}

// dropProblemValues removes the plan values that the unresolved problems name (the report offered with a refusal carries only what was understood).
func dropProblemValues(p *assistantPlan, problems []planProblem) {
	for _, pr := range problems {
		switch pr.Kind {
		case "user":
			p.Users = slices.DeleteFunc(p.Users, func(u string) bool { return containsFold(pr.Values, u) })
		case "database":
			p.Databases = slices.DeleteFunc(p.Databases, func(d string) bool { return containsFold(pr.Values, d) })
		}
	}
}

func problemNotes(problems []planProblem) []string {
	out := make([]string, 0, len(problems))
	for _, p := range problems {
		out = append(out, p.Note)
	}
	return out
}

func problemKinds(problems []planProblem) []string {
	var out []string
	for _, p := range problems {
		if !slices.Contains(out, p.Kind) {
			out = append(out, p.Kind)
		}
	}
	return out
}

// ---- what changed against the model's plan ----

// planRepairs lists what the check and the question guards changed against the model's own plan: operation, user, database and time filters.
func planRepairs(model, final assistantPlan) []AskPlanRepair {
	var out []AskPlanRepair
	set := func(kind string, was, now []string, norm func(string) string) {
		w, n := map[string]string{}, map[string]string{}
		for _, x := range was {
			w[norm(x)] = x
		}
		for _, x := range now {
			n[norm(x)] = x
		}
		var added, removed []string
		for k, x := range n {
			if _, ok := w[k]; !ok && k != "" {
				added = append(added, x)
			}
		}
		for k, x := range w {
			if _, ok := n[k]; !ok && k != "" {
				removed = append(removed, x)
			}
		}
		slices.Sort(added)
		slices.Sort(removed)
		switch {
		case len(added) > 0 && len(removed) > 0:
			out = append(out, AskPlanRepair{Kind: kind, Action: "replaced", Value: strings.Join(removed, ", ") + " -> " + strings.Join(added, ", ")})
		case len(added) > 0:
			out = append(out, AskPlanRepair{Kind: kind, Action: "added", Value: strings.Join(added, ", ")})
		case len(removed) > 0:
			out = append(out, AskPlanRepair{Kind: kind, Action: "removed", Value: strings.Join(removed, ", ")})
		}
	}
	lower := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	// "repaired" means the number would otherwise have been different. A model that expressed the operation another valid way (the class "dcl" for
	// GRANT, an upper-case name, the bare command in sql_contains, a phrase that starts with it) filters on the same statement verbs as the final
	// plan: that is not an omission, whatever the written form (the guards add the named operation next to a class, which narrows nothing).
	if !slices.Equal(effectiveOpVerbs(model), effectiveOpVerbs(final)) {
		set("operation", model.Operations, final.Operations, lower)
	}
	set("user", model.Users, final.Users, func(s string) string { return askFold(strings.TrimSpace(s)) })
	set("database", model.Databases, final.Databases, func(s string) string { return askFold(strings.TrimSpace(s)) })
	set("object", model.Objects, final.Objects, func(s string) string { return askFold(strings.TrimSpace(s)) })
	mr, fr := strings.TrimSpace(model.From+".."+model.To), strings.TrimSpace(final.From+".."+final.To)
	if planRangeKey(model) != planRangeKey(final) {
		switch {
		case model.From == "" && final.From != "":
			out = append(out, AskPlanRepair{Kind: "time", Action: "added", Value: fr})
		case model.From != "" && final.From == "":
			out = append(out, AskPlanRepair{Kind: "time", Action: "removed", Value: mr})
		default:
			out = append(out, AskPlanRepair{Kind: "time", Action: "replaced", Value: mr + " -> " + fr})
		}
	}
	return out
}

// effectiveOpVerbs: the statement verbs a plan filters on through its operation filter (what resolvePlan builds: the verbs of every named class,
// plus the bare commands of sql_contains that sqlToOps turns into operations, plus the leading verb of a phrase such as "GRANT SELECT ON"). Sorted, unique.
func effectiveOpVerbs(p assistantPlan) []string {
	var verbs []string
	add := func(op string) {
		op = strings.ToLower(strings.TrimSpace(op))
		for _, c := range askOpClasses {
			if c.key == op {
				verbs = append(verbs, c.verbs...)
			}
		}
	}
	for _, o := range p.Operations {
		add(o)
	}
	for _, x := range p.SQLContains {
		if w := strings.Fields(strings.ToLower(x)); len(w) > 0 {
			add(w[0])
		}
	}
	verbs = uniqStrings(verbs)
	slices.Sort(verbs)
	return verbs
}

// planRangeKey: the plan's range as the day or instant it names. A clock time that only restates the day boundary ("2026-12-11 23:59", "... 00:00:00")
// is the same range as the date alone, so it is not a repair.
func planRangeKey(p assistantPlan) string {
	norm := func(s string, end bool) string {
		s = strings.TrimSpace(s)
		day, clock, ok := strings.Cut(s, " ")
		if !ok {
			return s
		}
		clock = strings.TrimSpace(clock)
		if (!end && (clock == "00:00" || clock == "00:00:00")) || (end && (clock == "23:59" || clock == "23:59:59")) {
			return day
		}
		return s
	}
	f, t := norm(p.From, false), norm(p.To, true)
	if f == "" && t == "" {
		return ".."
	}
	return f + ".." + t
}

// planPath names the path from the repairs.
func planPath(repairs []AskPlanRepair) string {
	if len(repairs) == 0 {
		return "model"
	}
	return "repaired"
}

// ---- refusal and applied filters ----

// refusedAnswer is the plain statement that no reliable query could be built (never a number for a different question).
func refusedAnswer(problems []planProblem) Loc {
	var tr, en []string
	for _, p := range problems {
		tr, en = append(tr, p.TR), append(en, p.EN)
	}
	return L("Bu soru için güvenilir bir sorgu kuramadım ("+strings.Join(tr, "; ")+"). Başka bir soruya ait bir sayı göstermemek için sayım yapmadım; sorunun anlaşılan süzgeçleriyle ilgili raporu açabilir ya da soruyu daha açık yazabilirsiniz.",
		"I could not build a reliable query for this question ("+strings.Join(en, "; ")+"). I did not count anything, so no number for a different question is shown; you can open the matching report with the filters I did understand, or rephrase the question.")
}

// appliedFilters states the filters the answer was actually computed with (operation, range, user, database), so a mismatch with the question is
// visible to the reader. Filters the user removed (ignore) are not listed.
func appliedFilters(plan askPlan, ignore map[string]bool) Loc {
	var tr, en []string
	kinds := []struct {
		kind  string
		trLbl string
		enLbl string
	}{{"op", "işlem", "operation"}, {"time", "aralık", "range"}, {"user", "kullanıcı", "user"}, {"database", "veritabanı", "database"}}
	for _, k := range kinds {
		for _, f := range plan.Filters {
			if f.Kind != k.kind || ignore[f.Key] {
				continue
			}
			tr, en = append(tr, k.trLbl+": "+f.Label.TR), append(en, k.enLbl+": "+f.Label.EN)
		}
	}
	if len(tr) == 0 {
		return Loc{}
	}
	return L(" "+askFiltersAppliedTR+" — "+strings.Join(tr, "; ")+".", " "+askFiltersAppliedEN+" — "+strings.Join(en, "; ")+".")
}

// The words that open the filters line of a pipeline answer: the plain answer's guard looks for them (a model text that imitates a computed answer is discarded; assistant_chat_plain.go).
const (
	askFiltersAppliedTR = "Uygulanan süzgeçler"
	askFiltersAppliedEN = "Filters applied"
)

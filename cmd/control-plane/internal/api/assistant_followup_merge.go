// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Follow-up questions on the local model (2.0.141). A 9 B model cannot be trusted to merge a new message into an earlier plan (lab build 15: the user dropped, a previous user leaked into an
// unrelated question, "peki dun?" planned the last hour again, the standalone question came back in the wrong language). So the model does only what it is good at: it plans the NEW message ALONE,
// with the unchanged first-turn request (same prompt, same cache). Go does the rest, deterministically:
//
//  1. groundedFields: which parts of that plan the message itself states (the plan check's own grounding: names the text supports, the time parser's range, the operation words, the answer
//     form the words ask for). Anything else in the model's plan is not used for a follow-up.
//  2. decideFollowUp: is the message a follow-up of the earlier question? There is an earlier plan, and the message is not a complete question on its own: it starts with a follow-up cue
//     (askFollowCues), or it has no question/measure word (askMeasureRe) and states only a time and/or filter values. A message with its own measure word and no cue is standalone: nothing is inherited.
//  3. mergeFollowUp: the earlier plan, with every field the message grounds replaced; everything else is kept. The merged plan is the plan of the turn (and is saved as the next turn's earlier plan).
//
// The answer says what was kept and what changed (followUpNote), built from the merged plan in the chat's language; the answer sentence's own "Filters applied" line lists the values.

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
)

// askFollowUp is the conversation context of one question: the previous user question and, when that turn was answered by the question pipeline, the plan it ran with.
type askFollowUp struct {
	Question string
	Plan     *assistantPlan // nil when the previous turn had no plan (it was answered another way, or the chat is not saved): then no message is a follow-up
}

type askFollowUpKey struct{}

// errFollowUpUnclear: the message is a follow-up (a cue, an earlier plan) but states nothing that changes the earlier question ("and the day before?" when no time can be read from it). The chat answers
// with a fixed text and keeps the earlier plan; it must NOT hand the message to the model (lab build 16: the plain path imitated the earlier answer and invented a count).
var errFollowUpUnclear = errL("önceki sorudan neyin değişeceği anlaşılamadı", "it is unclear what to change in the previous question")

// followUpUnclearText is the fixed answer for errFollowUpUnclear.
func followUpUnclearText(lang, prevQuestion string) string {
	q := directClip(mdCell(prevQuestion), 120)
	if lang == "en" {
		return "I could not tell what to change in the previous question (“" + q + "”). Say the period, user or operation, for example “and on 14 December?”"
	}
	return "Önceki soruda neyi değiştireceğinizi anlayamadım (“" + q + "”). Dönemi, kullanıcıyı ya da işlemi söyleyin, örneğin “peki 14 Aralık'ta?”"
}

// withAskFollowUp puts the follow-up context into the context the question pipeline runs with (nil = a first question).
func withAskFollowUp(ctx context.Context, fu *askFollowUp) context.Context {
	if fu == nil || fu.Plan == nil {
		return ctx
	}
	return context.WithValue(ctx, askFollowUpKey{}, fu)
}

func askFollowUpFrom(ctx context.Context) *askFollowUp {
	fu, _ := ctx.Value(askFollowUpKey{}).(*askFollowUp)
	return fu
}

// AskFollowUpInfo: what a follow-up kept from the earlier question's plan and what the new message changed (field kinds: time, user, database, object, server, client, engine, operation,
// status, violations, logins, time_of_day, sensitive, rows, account, dormant, sequence, answer).
type AskFollowUpInfo struct {
	Kept    []string `json:"kept"`
	Changed []string `json:"changed"`
}

// askFollowCues: how a message that continues the earlier question starts (folded text, whole words, at the start of the message). One table; askFollowCueTest keeps both languages covered.
var askFollowCues = []string{
	// English
	"and", "also", "but", "then", "now", "only", "same", "again", "or", "what about", "how about", "what if", "and what", "and for", "same for", "just",
	// Turkish: the forms of the English cues above (2.0.141: "geri kalani ne olacak?" is "and what about the rest?" and was not recognised). Per English cue:
	//   and -> ve, bir de, bide, hem de      also -> ayrica, ek olarak, bunun yaninda      but -> ama, fakat, ancak, lakin      then -> o zaman, sonra, daha sonra, ardindan, bu durumda
	//   now -> simdi                          only/just -> sadece, yalniz, yalnizca, sirf   same -> ayni, aynisi, aynisini, aynilari, ayni sey, ayni sekilde, bunun, onun, bunu, onu, bunu da, onu da
	//   again -> tekrar, bir daha, bir kez daha                                         or -> ya da, yada, veya, yoksa, ya
	//   what about / how about / what if / and what -> peki, peki ya, ya, and the rest of a list: geri kalan(i/lar/lari), digeri / digerleri. Not cues on purpose: "kalan", "diger", "yine", "yeniden", "su an", "artik" (they start questions of their own: "kalan disk", "yeniden baslatma olaylari", "su an kac oturum var")
	"peki", "ya", "aynisi", "ayni", "aynisini", "aynilari", "ayni sey", "ayni sekilde", "bir de", "bide", "hem de", "sadece", "yalniz", "yalnizca", "sirf", "simdi",
	"bunun", "onun", "bunu", "onu", "bunu da", "onu da", "o zaman", "sonra", "daha sonra", "ardindan", "bu durumda", "ve", "ayrica", "ek olarak", "bunun yaninda", "ama", "fakat", "ancak", "lakin",
	"peki ya", "tekrar", "bir daha", "bir kez daha", "ya da", "yada", "veya", "yoksa",
	"geri kalan", "geri kalani", "geri kalanlar", "geri kalanlari", "digeri", "digerleri", "digerlerini",
}

// askFollowTails: how a Turkish follow-up ENDS when it asks "and what about X?" without a leading cue: "<X> ne olacak?", "<X> ne olur?" (folded words, at the end of the message).
var askFollowTails = [][]string{{"ne", "olacak"}, {"ne", "olur"}, {"ne", "olacagi"}, {"ne", "durumda"}}

// askMeasureRe: the words that make a message a question of its own: a question or measure word (folded text). "what about" / "how about" are cues, not measures: the cue test runs first.
var askMeasureRe = regexp.MustCompile(`\b(how many|how much|how often|how long|number of|count|show|list|display|which|who|whom|whose|what|when|where|top|most|first|latest|find|give|tell|` +
	`kac|kaci|sayisi|adet|goster|listele|hangi|hangisi|kim|kimler|kimin|ne|nedir|neler|nerede|ne zaman|en cok|en fazla|ilk|en son|son kez|bul|ver|say)\b`)

var askLeadPunctRe = regexp.MustCompile(`^[^a-z0-9]+`)

// hasFollowCue: the message starts with one of the follow-up cues.
func hasFollowCue(q string) bool {
	f := askLeadPunctRe.ReplaceAllString(askFold(q), "")
	words := strings.Fields(strings.Map(func(r rune) rune {
		if r == '?' || r == '.' || r == ',' || r == '!' || r == ':' || r == ';' {
			return ' '
		}
		return r
	}, f))
	for _, cue := range askFollowCues {
		cw := strings.Fields(cue)
		if len(words) >= len(cw) && slices.Equal(words[:len(cw)], cw) {
			return true
		}
	}
	// "<X> ne olacak?": only when something precedes the tail (a bare "ne olur?" is no follow-up).
	for _, tail := range askFollowTails {
		if len(words) > len(tail) && slices.Equal(words[len(words)-len(tail):], tail) {
			return true
		}
	}
	return false
}

// hasMeasureWord: the message has its own question / measure word.
func hasMeasureWord(q string) bool { return askMeasureRe.MatchString(askFold(q)) }

// groundedFields is the part of the plan the message itself states, as a partial plan (only what is stated is set). raw is the plan after the question guards and the plan check (guardAssistantPlan,
// reconcilePlan) for this message alone; of it, only what the text supports is taken: the time from the time parser, names the text supports, operations and SQL phrases the words name, values
// that appear in the text, flags from the question's own words and the answer form its words ask for.
func groundedFields(raw assistantPlan, q string, now time.Time) assistantPlan {
	var g assistantPlan
	f := askFold(q)
	if from, to, ok := questionTimeRange(q, now); ok {
		g.From, g.To = from, to
	}
	for _, u := range raw.Users {
		if nameInQuestion(u, q) {
			g.Users = append(g.Users, u)
		}
	}
	for _, d := range raw.Databases {
		if nameInQuestion(d, q) {
			g.Databases = append(g.Databases, d)
		}
	}
	inText := func(vals []string) (out []string) {
		for _, v := range vals {
			if fv := askFold(strings.TrimSpace(v)); fv != "" && strings.Contains(f, fv) {
				out = append(out, v)
			}
		}
		return out
	}
	g.Objects, g.Servers, g.Clients = inText(raw.Objects), inText(raw.Servers), inText(raw.Clients)
	g.Engines = slices.Clone(raw.Engines) // questionEngines already keeps only the engines the text names
	if len(questionNamedOps(q)) > 0 {
		g.Operations = slices.Clone(raw.Operations)
	}
	g.SQLContains = inText(raw.SQLContains)
	for _, ph := range questionSQLPhrases(q) {
		if !containsFold(g.SQLContains, ph) {
			g.SQLContains = append(g.SQLContains, ph)
		}
	}
	g.FailedOnly = raw.FailedOnly && askFailedRe.MatchString(f)
	g.ViolationsOnly = raw.ViolationsOnly && askViolationRe.MatchString(f)
	g.LoginFailed = raw.LoginFailed
	// The concept fields come from the question's own rules (the model's are dropped unless the rule confirms them).
	g.TimeOfDay, g.Sensitive, g.MinRows, g.RowsKind, g.AccountKind, g.Dormant, g.Sequence = raw.TimeOfDay, slices.Clone(raw.Sensitive), raw.MinRows, raw.RowsKind, raw.AccountKind, raw.Dormant, raw.Sequence
	g.Answer, g.GroupBy, _ = statedAnswerForm(q, raw)
	return g
}

var askListWordRe = regexp.MustCompile(`\b(show|list|display|which|who|find|give|goster|listele|hangi|hangisi|kim|kimler|bul|ver)\b`)

// statedAnswerForm: the answer form the message's own words ask for ("" = it states none): most (top, with its dimension), first, last, when, count or list.
func statedAnswerForm(q string, raw assistantPlan) (answer, groupBy string, ok bool) {
	f := askFold(q)
	if dim, _ := questionGroupBy(q); dim != "" {
		return "top", dim, true
	}
	switch {
	case askFirstRe.MatchString(f):
		return "first", "", true
	case askLastRe.MatchString(f):
		return "last", "", true
	case askCountRe.MatchString(f):
		return "count", "", true
	case askWhenRe.MatchString(f):
		return "when", "", true
	case askListWordRe.MatchString(f):
		return "list", "", true
	}
	return "", "", false
}

// resolveFollowUp is the whole decision for one turn: raw is the plan of the new message alone (after the question guards and the plan check), prev the earlier turn's plan. followed=false: the
// message stands alone (raw is used as it is). followed=true with info=nil: it is a follow-up that changes nothing. Otherwise the merged plan and what was kept / changed.
func resolveFollowUp(raw assistantPlan, q string, now time.Time, prev *assistantPlan) (plan assistantPlan, info *AskFollowUpInfo, followed bool) {
	g := groundedFields(raw, q, now)
	if from, to, ok := relativeBeforeRange(q, prev, now); ok { // "the day before": relative to the earlier question's range, not to today
		g.From, g.To = from, to
	}
	if !decideFollowUp(q, g, prev) {
		return raw, nil, false
	}
	plan, info = mergeFollowUp(*prev, g, q)
	return plan, info, true
}

// groundedAny: the message states something that can be merged.
func groundedAny(g assistantPlan) bool {
	return g.From != "" || len(g.Users)+len(g.Databases)+len(g.Objects)+len(g.Servers)+len(g.Clients)+len(g.Engines)+len(g.Operations)+len(g.SQLContains) > 0 ||
		g.FailedOnly || g.ViolationsOnly || g.LoginFailed || g.TimeOfDay != "" || len(g.Sensitive) > 0 || g.MinRows > 0 || g.AccountKind != "" || g.Dormant || g.Sequence != ""
}

// decideFollowUp is the rule: there is an earlier plan, and the message is not a complete question on its own. It continues the earlier question when it starts with a follow-up cue, or when it
// has no question / measure word and states a time and/or filter values (grounded). A message with its own measure word and no cue is standalone: nothing is inherited. grounded is
// groundedFields of the message.
func decideFollowUp(q string, grounded assistantPlan, prev *assistantPlan) bool {
	if prev == nil {
		return false
	}
	if hasFollowCue(q) {
		return true
	}
	if hasMeasureWord(q) {
		return false
	}
	return groundedAny(grounded)
}

// mergeFollowUp is the earlier plan with every field the message grounds replaced; everything else is kept. info lists the kinds kept and the kinds changed; nil when the message changes nothing
// (a cue and nothing else: there is no question to run). A new operation or SQL phrase replaces both (they describe one filter); the answer form is replaced only when the message states one.
func mergeFollowUp(prev, g assistantPlan, q string) (merged assistantPlan, info *AskFollowUpInfo) {
	m := cloneAssistantPlan(prev)
	changed := map[string]bool{}
	repl := func(kind string, has bool, set func()) {
		if has {
			set()
			changed[kind] = true
		}
	}
	repl("time", g.From != "", func() { m.From, m.To = g.From, g.To })
	repl("user", len(g.Users) > 0, func() { m.Users = slices.Clone(g.Users) })
	repl("database", len(g.Databases) > 0, func() { m.Databases = slices.Clone(g.Databases) })
	repl("object", len(g.Objects) > 0, func() { m.Objects = slices.Clone(g.Objects) })
	repl("server", len(g.Servers) > 0, func() { m.Servers = slices.Clone(g.Servers) })
	repl("client", len(g.Clients) > 0, func() { m.Clients = slices.Clone(g.Clients) })
	repl("engine", len(g.Engines) > 0, func() { m.Engines = slices.Clone(g.Engines) })
	// The event kind is ONE slot (2.0.141, lab build 16): what kind of rows the question is about. When the message grounds any member the whole group is replaced by what the message grounds
	// and the other members are cleared ("failed logins last week" -> "only SELECT" must not keep the login concept; "... and DROP?" must not carry the login-attempts note).
	repl("event", eventKindGrounded(g), func() { replaceEventKind(&m, prev, g) })
	repl("time_of_day", g.TimeOfDay != "", func() { m.TimeOfDay = g.TimeOfDay })
	repl("sensitive", len(g.Sensitive) > 0, func() { m.Sensitive = slices.Clone(g.Sensitive) })
	repl("rows", g.MinRows > 0, func() { m.MinRows, m.RowsKind = g.MinRows, g.RowsKind })
	repl("account", g.AccountKind != "", func() { m.AccountKind = g.AccountKind })
	repl("dormant", g.Dormant, func() { m.Dormant = true })
	if g.Answer != "" && (g.Answer != prev.Answer || g.GroupBy != prev.GroupBy) {
		m.Answer, m.GroupBy = g.Answer, g.GroupBy
		changed["answer"] = true
	}
	if len(changed) == 0 {
		return prev, nil
	}
	info = &AskFollowUpInfo{Kept: []string{}, Changed: []string{}}
	for _, k := range followKinds {
		switch {
		case changed[k]:
			info.Changed = append(info.Changed, k)
		case k != "answer" && planHasKind(m, k):
			info.Kept = append(info.Kept, k)
		}
	}
	return m, info
}

// The event-kind group: the plan fields that select WHAT KIND of event the question counts. Operation and SQL phrase (which SQL commands), failed (only failed SQL statements), violations (the policy
// violation rows instead of SQL executions), failed logins (login attempts, not SQL) and the failed-then-successful login sequence. They answer one question - "which events?" - and several of them together
// contradict each other (login attempts AND a SELECT statement: no rows), so they are one slot. Who / where / when / how much (user, database, table, server, client, engine, time, time of day, sensitive
// data, row count, account type, dormant accounts) are separate slots.
func eventKindSet(p assistantPlan) bool {
	return len(p.Operations)+len(p.SQLContains) > 0 || p.FailedOnly || p.ViolationsOnly || p.LoginFailed || p.Sequence != ""
}

// eventKindGrounded: the message grounds a member of the event-kind group.
func eventKindGrounded(g assistantPlan) bool { return eventKindSet(g) }

// replaceEventKind sets the event kind of m from what the message grounds. One refinement keeps an SQL operation: a message that grounds ONLY "failed" (also the failed ones) on an earlier question about
// SQL commands narrows them to the failed ones (failed DROP statements are still DROP statements); it does not turn them into every failed statement.
func replaceEventKind(m *assistantPlan, prev, g assistantPlan) {
	onlyFailed := g.FailedOnly && !g.LoginFailed && !g.ViolationsOnly && g.Sequence == "" && len(g.Operations)+len(g.SQLContains) == 0
	if onlyFailed && len(prev.Operations)+len(prev.SQLContains) > 0 && !prev.LoginFailed && !prev.ViolationsOnly && prev.Sequence == "" {
		m.FailedOnly = true
		return
	}
	m.Operations, m.SQLContains = slices.Clone(g.Operations), slices.Clone(g.SQLContains)
	m.FailedOnly, m.ViolationsOnly, m.LoginFailed, m.Sequence = g.FailedOnly, g.ViolationsOnly, g.LoginFailed, g.Sequence
	if g.LoginFailed || g.Sequence != "" { // a login event is not a failed SQL statement
		m.FailedOnly = false
	}
}

// followKinds: the order the kinds are listed in.
var followKinds = []string{"time", "user", "database", "object", "server", "client", "engine", "event", "time_of_day", "sensitive", "rows", "account", "dormant", "answer"}

func planHasKind(p assistantPlan, kind string) bool {
	switch kind {
	case "time":
		return p.From != ""
	case "user":
		return len(p.Users) > 0
	case "database":
		return len(p.Databases) > 0
	case "object":
		return len(p.Objects) > 0
	case "server":
		return len(p.Servers) > 0
	case "client":
		return len(p.Clients) > 0
	case "engine":
		return len(p.Engines) > 0
	case "event":
		return eventKindSet(p)
	case "time_of_day":
		return p.TimeOfDay != ""
	case "sensitive":
		return len(p.Sensitive) > 0
	case "rows":
		return p.MinRows > 0
	case "account":
		return p.AccountKind != ""
	case "dormant":
		return p.Dormant
	}
	return false
}

var followKindLabels = map[string]Loc{
	"time": L("zaman", "time"), "user": L("kullanıcı", "user"), "database": L("veritabanı", "database"), "object": L("tablo", "table"), "server": L("sunucu", "server"),
	"client": L("istemci", "client"), "engine": L("veritabanı türü", "database type"), "event": L("olay türü", "event kind"),
	"time_of_day": L("saat dilimi", "time of day"), "sensitive": L("hassas veri", "sensitive data"),
	"rows": L("satır sayısı", "row count"), "account": L("hesap türü", "account type"), "dormant": L("uykudaki hesap", "dormant accounts"),
	"answer": L("soru biçimi", "question form"),
}

// The fixed words of the follow-up line (the plain answer's guard looks for them too).
const (
	followUpOpenEN  = "Follow-up to “"
	followUpCloseTR = "” sorusunun devamı"
)

// followUpNote is the line the chat answer starts with for a follow-up, written from the merged plan in the chat's language (never model text): the earlier question, what was kept, what changed.
func followUpNote(info *AskFollowUpInfo, prevQuestion string, en bool) string {
	if info == nil {
		return ""
	}
	label := func(kinds []string) string {
		out := make([]string, 0, len(kinds))
		for _, k := range kinds {
			if l, ok := followKindLabels[k]; ok {
				if en {
					out = append(out, l.EN)
				} else {
					out = append(out, l.TR)
				}
			}
		}
		return strings.Join(out, ", ")
	}
	prevQuestion = mdCell(directClip(prevQuestion, 120))
	kept, changed := label(info.Kept), label(info.Changed)
	if en {
		s := followUpOpenEN + prevQuestion + "”"
		if kept != "" {
			s += "; kept: " + kept
		}
		return s + "; changed: " + changed + "."
	}
	s := "“" + prevQuestion + followUpCloseTR
	if kept != "" {
		s += "; korunan: " + kept
	}
	return s + "; değişen: " + changed + "."
}

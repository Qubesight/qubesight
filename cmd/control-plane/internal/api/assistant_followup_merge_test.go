// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// Follow-ups on the local model: the model plans the new message alone, Go decides and merges (assistant_followup_merge.go). These tests replay the conversations of lab build 15 with the plans a
// 9 B model returned for each message ALONE (including its usual mistakes: "list" as the answer form, a copied time range).

var followNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC) // a Thursday: "this week" is 14-17 Dec, "last week" 7-13 Dec
var followVocab = askVocab{Users: []string{"QS141T", "ATA", "ZEYNEP"}}

type followStep struct {
	q       string
	model   string // what the model returned for this message alone
	follow  bool
	changed []string
	kept    []string
	check   func(t *testing.T, p assistantPlan)
}

// runFollowConversation plays the steps like askInner does: plan check of the message alone, then resolveFollowUp against the earlier turn's plan.
func runFollowConversation(t *testing.T, steps []followStep) {
	t.Helper()
	var prev *assistantPlan
	for i, st := range steps {
		raw, err := parseAssistantPlan(st.model, st.q, followNow)
		if err != nil {
			t.Fatalf("step %d %q: %v", i+1, st.q, err)
		}
		questionHosts(&raw, st.q, followVocab)
		reconcilePlan(&raw, st.q, followVocab, followNow)
		plan, info, followed := resolveFollowUp(raw, st.q, followNow, prev)
		if followed != st.follow {
			t.Fatalf("step %d %q: followed=%v, want %v", i+1, st.q, followed, st.follow)
		}
		if followed {
			if info == nil {
				t.Fatalf("step %d %q: a follow-up with nothing changed", i+1, st.q)
			}
			if !slices.Equal(info.Changed, st.changed) || !slices.Equal(info.Kept, st.kept) {
				t.Fatalf("step %d %q: changed %v kept %v, want changed %v kept %v", i+1, st.q, info.Changed, info.Kept, st.changed, st.kept)
			}
		}
		st.check(t, plan)
		p := plan
		prev = &p
	}
}

func wantRange(from, to string) func(*testing.T, assistantPlan) {
	return func(t *testing.T, p assistantPlan) {
		t.Helper()
		if p.From != from || p.To != to {
			t.Fatalf("range %s..%s, want %s..%s", p.From, p.To, from, to)
		}
	}
}

func and(fs ...func(*testing.T, assistantPlan)) func(*testing.T, assistantPlan) {
	return func(t *testing.T, p assistantPlan) {
		t.Helper()
		for _, f := range fs {
			f(t, p)
		}
	}
}

func wantUsers(u ...string) func(*testing.T, assistantPlan) {
	return func(t *testing.T, p assistantPlan) {
		t.Helper()
		if !slices.Equal(p.Users, u) && !(len(u) == 0 && len(p.Users) == 0) {
			t.Fatalf("users %v, want %v", p.Users, u)
		}
	}
}

func wantAnswer(a string) func(*testing.T, assistantPlan) {
	return func(t *testing.T, p assistantPlan) {
		t.Helper()
		if p.Answer != a {
			t.Fatalf("answer %q, want %q", p.Answer, a)
		}
	}
}

func wantOps(o ...string) func(*testing.T, assistantPlan) {
	return func(t *testing.T, p assistantPlan) {
		t.Helper()
		if !slices.Equal(p.Operations, o) && !(len(o) == 0 && len(p.Operations) == 0) {
			t.Fatalf("operations %v, want %v", p.Operations, o)
		}
	}
}

// Lab build 15, English: today -> and yesterday? -> same for user X -> an unrelated question (nothing inherited) -> and last week?
func TestFollowUpEnglishLabConversation(t *testing.T) {
	runFollowConversation(t, []followStep{
		{q: "How many queries today?", model: `{"from":"2026-12-17","to":"2026-12-17","answer":"count"}`,
			check: and(wantRange("2026-12-17", "2026-12-17"), wantAnswer("count"), wantUsers())},
		{q: "and yesterday?", model: `{"from":"2026-12-16","to":"2026-12-16","answer":"list"}`, follow: true, changed: []string{"time"}, kept: nil,
			check: and(wantRange("2026-12-16", "2026-12-16"), wantAnswer("count"), wantUsers())},
		{q: "same for user QS141T", model: `{"users":["QS141T"],"answer":"list"}`, follow: true, changed: []string{"user"}, kept: []string{"time"},
			check: and(wantRange("2026-12-16", "2026-12-16"), wantAnswer("count"), wantUsers("QS141T"))},
		// An unrelated question with its own measure word and no cue: nothing of the earlier plan (the user) is inherited.
		{q: "How many DROP statements this week?", model: `{"operations":["drop"],"from":"2026-12-14","to":"2026-12-17","answer":"count"}`,
			check: and(wantRange("2026-12-14", "2026-12-17"), wantAnswer("count"), wantUsers(), wantOps("drop"))},
		// The follow-up of the unrelated question builds on IT: no leaked user, the previous CALENDAR week.
		{q: "and last week?", model: `{"from":"2026-12-10","to":"2026-12-16","answer":"list"}`, follow: true, changed: []string{"time"}, kept: []string{"event"},
			check: and(wantRange("2026-12-07", "2026-12-13"), wantAnswer("count"), wantUsers(), wantOps("drop"))},
	})
}

// Lab build 15, Turkish: last hour -> peki dun? -> aynisi X kullanicisi icin; and "peki gecen hafta?" after "this week".
func TestFollowUpTurkishLabConversation(t *testing.T) {
	runFollowConversation(t, []followStep{
		{q: "Son bir saatte kaç olay oldu?", model: `{"from":"2026-12-17","to":"2026-12-17","answer":"count"}`,
			check: and(wantRange("2026-12-17 11:00:00", "2026-12-17 12:00:00"), wantAnswer("count"))},
		// The model copied the earlier range; the new message's own time is what counts.
		{q: "peki dün?", model: `{"from":"2026-12-17","to":"2026-12-17","answer":"count"}`, follow: true, changed: []string{"time"}, kept: nil,
			check: and(wantRange("2026-12-16", "2026-12-16"), wantAnswer("count"))},
		{q: "aynısı QS141T kullanıcısı için", model: `{"users":["QS141T"],"answer":"list"}`, follow: true, changed: []string{"user"}, kept: []string{"time"},
			check: and(wantRange("2026-12-16", "2026-12-16"), wantAnswer("count"), wantUsers("QS141T"))},
	})
	runFollowConversation(t, []followStep{
		{q: "Bu hafta kaç DROP komutu çalıştırıldı?", model: `{"operations":["drop"],"from":"2026-12-14","to":"2026-12-17","answer":"count"}`,
			check: and(wantRange("2026-12-14", "2026-12-17"), wantAnswer("count"), wantOps("drop"))},
		{q: "peki geçen hafta?", model: `{"from":"2026-12-10","to":"2026-12-16","answer":"list"}`, follow: true, changed: []string{"time"}, kept: []string{"event"},
			check: and(wantRange("2026-12-07", "2026-12-13"), wantAnswer("count"), wantOps("drop"))},
	})
}

// A chain of three follow-ups: every turn builds on the merged plan of the turn before; a field changed once stays changed.
func TestFollowUpChainOfThree(t *testing.T) {
	runFollowConversation(t, []followStep{
		{q: "How many DROP statements were there this week?", model: `{"operations":["drop"],"from":"2026-12-14","to":"2026-12-17","answer":"count"}`,
			check: and(wantRange("2026-12-14", "2026-12-17"), wantOps("drop"), wantAnswer("count"))},
		{q: "only for user ATA", model: `{"users":["ATA"],"answer":"list"}`, follow: true, changed: []string{"user"}, kept: []string{"time", "event"},
			check: and(wantRange("2026-12-14", "2026-12-17"), wantOps("drop"), wantUsers("ATA"), wantAnswer("count"))},
		{q: "and yesterday?", model: `{"from":"2026-12-16","to":"2026-12-16"}`, follow: true, changed: []string{"time"}, kept: []string{"user", "event"},
			check: and(wantRange("2026-12-16", "2026-12-16"), wantOps("drop"), wantUsers("ATA"), wantAnswer("count"))},
		{q: "what about user ZEYNEP?", model: `{"users":["ZEYNEP"],"answer":"list"}`, follow: true, changed: []string{"user"}, kept: []string{"time", "event"},
			check: and(wantRange("2026-12-16", "2026-12-16"), wantOps("drop"), wantUsers("ZEYNEP"), wantAnswer("count"))},
	})
}

// The follow-up states a measure itself: that part of the question form changes, the rest is kept.
func TestFollowUpWithItsOwnMeasureReplacesTheAnswerForm(t *testing.T) {
	runFollowConversation(t, []followStep{
		{q: "How many DROP statements were there this week?", model: `{"operations":["drop"],"from":"2026-12-14","to":"2026-12-17","answer":"count"}`,
			check: wantAnswer("count")},
		{q: "and who ran the most?", model: `{"group_by":"user","answer":"top"}`, follow: true, changed: []string{"answer"}, kept: []string{"time", "event"},
			check: func(t *testing.T, p assistantPlan) {
				if p.Answer != "top" || p.GroupBy != "user" || p.From != "2026-12-14" || len(p.Operations) != 1 {
					t.Fatalf("plan %+v", p)
				}
			}},
	})
}

// A message with its own measure / question word and no cue is a question of its own, whatever the earlier plan was (this is what stops the leak).
func TestStandaloneQuestionInheritsNothing(t *testing.T) {
	prev := &assistantPlan{Users: []string{"QS141T"}, Operations: []string{"drop"}, From: "2026-12-16", To: "2026-12-16", Answer: "count"}
	for _, q := range []string{
		"How many DROP statements this week?", "Which table is read the most?", "Who ran DROP TABLE last week?", "Show the failed logins today", "List the events of ATA yesterday",
		"Bu hafta kaç DROP komutu çalıştırıldı?", "En çok hangi tablo okundu?", "Dün kim DROP çalıştırdı?", "Geçen hafta kaç olay var?", "When did ZEYNEP run TRUNCATE TABLE?",
	} {
		raw, _ := parseAssistantPlan(`{"answer":"list"}`, q, followNow)
		g := groundedFields(raw, q, followNow)
		if decideFollowUp(q, g, prev) {
			t.Errorf("%q must stand alone", q)
		}
	}
	// A message that states nothing at all (greeting, thanks) is not a follow-up either; and nothing earlier means nothing to continue.
	for _, q := range []string{"hello", "thanks", "teşekkürler"} {
		raw, _ := parseAssistantPlan(`{"answer":"list"}`, q, followNow)
		if decideFollowUp(q, groundedFields(raw, q, followNow), prev) {
			t.Errorf("%q states nothing to merge", q)
		}
	}
	raw, _ := parseAssistantPlan(`{"answer":"list"}`, "and yesterday?", followNow)
	if decideFollowUp("and yesterday?", groundedFields(raw, "and yesterday?", followNow), nil) {
		t.Error("no earlier plan: nothing to continue")
	}
}

// No cue, no measure word, only a time and/or filter values: a follow-up.
func TestMessageWithOnlyATimeOrFilterValuesIsAFollowUp(t *testing.T) {
	prev := &assistantPlan{Operations: []string{"drop"}, From: "2026-12-16", To: "2026-12-16", Answer: "count"}
	for _, q := range []string{"yesterday?", "last week", "dün?", "geçen hafta", "for user ATA", "ATA kullanıcısı için", "in 2025", "bugün"} {
		raw, _ := parseAssistantPlan(`{"users":["ATA"],"answer":"list"}`, q, followNow)
		questionHosts(&raw, q, followVocab)
		reconcilePlan(&raw, q, followVocab, followNow)
		if !decideFollowUp(q, groundedFields(raw, q, followNow), prev) {
			t.Errorf("%q should continue the earlier question", q)
		}
	}
}

// The cue table: EN and TR, at the start of the message only, whole words.
func TestFollowCueTable(t *testing.T) {
	yes := []string{
		"and yesterday?", "And for user ATA", "what about last week?", "How about ATA?", "same for user X", "Same", "also the failed ones", "now only DROP", "then yesterday", "only for ATA", "but yesterday", "just today", "again?",
		"peki dün?", "Peki ya geçen hafta?", "ya dün?", "aynısı ATA için", "aynı kullanıcı için", "bir de dün", "sadece DROP", "yalnız ATA", "yalnızca dün", "şimdi dün?", "bunun için bugün", "onun dünü", "o zaman dün", "ve dün?", "ayrıca ATA", "ama dün",
		"  “and yesterday?”", "...peki dün",
	}
	for _, q := range yes {
		if !hasFollowCue(q) {
			t.Errorf("%q should have a cue", q)
		}
	}
	no := []string{"How many events were there?", "Which user ran DROP?", "yesterday?", "dün?", "Bu hafta kaç olay var?", "Hangi tablo?", "android events", "ayrıntılı rapor", "okuma işlemleri", "sandbox users", "ya"[:0] + "show all"}
	for _, q := range no {
		if hasFollowCue(q) {
			t.Errorf("%q must not have a cue (a cue is a whole word at the start)", q)
		}
	}
}

// A cue and nothing that changes the earlier plan: a follow-up that has nothing to run (the pipeline answers it as a question it cannot take).
func TestCueWithoutContentChangesNothing(t *testing.T) {
	prev := &assistantPlan{From: "2026-12-16", To: "2026-12-16", Answer: "count"}
	raw, _ := parseAssistantPlan(`{"answer":"list"}`, "and then?", followNow)
	plan, info, followed := resolveFollowUp(raw, "and then?", followNow, prev)
	if !followed || info != nil || plan.From != prev.From {
		t.Fatalf("followed=%v info=%v plan=%+v", followed, info, plan)
	}
}

// The merge replaces what the message grounds and keeps the rest; operation, SQL phrase, failed, violations, failed logins and login sequence are ONE slot (the event kind); the earlier plan is not modified.
func TestMergeFollowUpFieldByField(t *testing.T) {
	prev := assistantPlan{Users: []string{"ATA"}, Databases: []string{"HR"}, Objects: []string{"payroll"}, Servers: []string{"192.0.2.5"}, Clients: []string{"198.51.100.1"}, Engines: []string{"ORACLE"},
		Operations: []string{"drop"}, SQLContains: []string{"DROP TABLE"}, From: "2026-12-16", To: "2026-12-16", FailedOnly: true, Answer: "top", GroupBy: "user", MinRows: 5, RowsKind: "returned"}
	g := assistantPlan{Operations: []string{"select"}, From: "2026-12-01", To: "2026-12-10"}
	m, info := mergeFollowUp(prev, g, "and selects in December")
	if m.From != "2026-12-01" || m.To != "2026-12-10" || !slices.Equal(m.Operations, []string{"select"}) || len(m.SQLContains) != 0 {
		t.Fatalf("time and operation replaced (operation clears the SQL phrase): %+v", m)
	}
	if !slices.Equal(m.Users, prev.Users) || !slices.Equal(m.Databases, prev.Databases) || !slices.Equal(m.Objects, prev.Objects) || !slices.Equal(m.Servers, prev.Servers) ||
		!slices.Equal(m.Clients, prev.Clients) || !slices.Equal(m.Engines, prev.Engines) || m.FailedOnly || m.Answer != "top" || m.GroupBy != "user" || m.MinRows != 5 {
		t.Fatalf("everything else kept: %+v", m)
	}
	if !slices.Equal(info.Changed, []string{"time", "event"}) || !slices.Equal(info.Kept, []string{"user", "database", "object", "server", "client", "engine", "rows"}) {
		t.Fatalf("info: %+v", info)
	}
	if !prev.FailedOnly || prev.From != "2026-12-16" || len(prev.SQLContains) != 1 {
		t.Fatal("the earlier plan must not be modified")
	}
	// Every other replaceable field.
	g = assistantPlan{Users: []string{"ZEYNEP"}, Databases: []string{"FIN"}, Objects: []string{"orders"}, Servers: []string{"192.0.2.6"}, Clients: []string{"198.51.100.2"}, Engines: []string{"MYSQL"}}
	m, info = mergeFollowUp(prev, g, "")
	if !slices.Equal(m.Users, g.Users) || !slices.Equal(m.Databases, g.Databases) || !slices.Equal(m.Objects, g.Objects) || !slices.Equal(m.Servers, g.Servers) || !slices.Equal(m.Clients, g.Clients) || !slices.Equal(m.Engines, g.Engines) {
		t.Fatalf("replaced: %+v", m)
	}
	if !slices.Equal(info.Changed, []string{"user", "database", "object", "server", "client", "engine"}) {
		t.Fatalf("info: %+v", info)
	}
}

// The note of a follow-up is built from the kinds in the chat's language, never from model text.
func TestFollowUpNoteIsWrittenInTheChatsLanguage(t *testing.T) {
	info := &AskFollowUpInfo{Kept: []string{"user", "event"}, Changed: []string{"time"}}
	en := followUpNote(info, "How many DROP statements were there this week?", true)
	tr := followUpNote(info, "Bu hafta kaç DROP komutu çalıştırıldı?", false)
	if en != "Follow-up to “How many DROP statements were there this week?”; kept: user, event kind; changed: time." {
		t.Fatalf("EN: %s", en)
	}
	if tr != "“Bu hafta kaç DROP komutu çalıştırıldı?” sorusunun devamı; korunan: kullanıcı, olay türü; değişen: zaman." {
		t.Fatalf("TR: %s", tr)
	}
	if followUpNote(nil, "x", true) != "" || strings.Contains(followUpNote(&AskFollowUpInfo{Changed: []string{"time"}}, "x", true), "kept") {
		t.Fatal("no info, no note; nothing kept, no kept list")
	}
}

// Time words (the pipeline's own parser): "last week" is the previous calendar week, the pair of "this week"; "yesterday" / "dun" is the full calendar day, with punctuation after it too;
// "last 7 days" stays a rolling range.
func TestTimeWordsLastWeekIsThePreviousCalendarWeek(t *testing.T) {
	for _, c := range []struct {
		now      time.Time
		q        string
		from, to string
	}{
		{followNow, "last week", "2026-12-07", "2026-12-13"}, // Thursday
		{followNow, "geçen hafta", "2026-12-07", "2026-12-13"},
		{followNow, "this week", "2026-12-14", "2026-12-17"},
		{followNow, "bu hafta", "2026-12-14", "2026-12-17"},
		{time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), "last week", "2026-12-07", "2026-12-13"}, // Monday
		{time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), "last week", "2026-12-07", "2026-12-13"}, // Sunday
		{followNow, "last 7 days", "2026-12-11", "2026-12-17"},
		{followNow, "son 7 gün", "2026-12-11", "2026-12-17"},
		{followNow, "in the past week", "2026-12-11", "2026-12-17"},
		{followNow, "yesterday", "2026-12-16", "2026-12-16"},
		{followNow, "peki dün?", "2026-12-16", "2026-12-16"},
		{followNow, "dün?", "2026-12-16", "2026-12-16"},
		{followNow, "dün", "2026-12-16", "2026-12-16"},
		{followNow, "dün kim giriş yaptı", "2026-12-16", "2026-12-16"},
		{followNow, "last month", "2026-11-01", "2026-11-30"},
		{followNow, "this month", "2026-12-01", "2026-12-17"},
	} {
		from, to, ok := questionTimeRange(c.q, c.now)
		if !ok || from != c.from || to != c.to {
			t.Errorf("%q at %s: %s..%s ok=%v, want %s..%s", c.q, c.now.Format("Mon 2006-01-02"), from, to, ok, c.from, c.to)
		}
	}
	// A week is the pair: "last week" never overlaps "this week".
	lf, lt, _ := questionTimeRange("last week", followNow)
	tf, _, _ := questionTimeRange("this week", followNow)
	if lt >= tf || lf >= lt {
		t.Fatalf("last week %s..%s overlaps this week from %s", lf, lt, tf)
	}
}

func wantEventKind(ops []string, failedSQL, violations, loginFailed bool, sequence string) func(*testing.T, assistantPlan) {
	return func(t *testing.T, p assistantPlan) {
		t.Helper()
		if (!slices.Equal(p.Operations, ops) && !(len(ops) == 0 && len(p.Operations) == 0)) || p.FailedOnly != failedSQL || p.ViolationsOnly != violations || p.LoginFailed != loginFailed || p.Sequence != sequence {
			t.Fatalf("event kind: ops=%v failed=%v violations=%v logins=%v sequence=%q; want ops=%v failed=%v violations=%v logins=%v sequence=%q",
				p.Operations, p.FailedOnly, p.ViolationsOnly, p.LoginFailed, p.Sequence, ops, failedSQL, violations, loginFailed, sequence)
		}
	}
}

// Lab build 16: the event kind is ONE slot. "failed logins last week" -> "only SELECT" kept the login concept and added SELECT (0 rows); "... what about user X and DROP?" kept the login-attempts note.
// The model's plans below are what it returns for each message alone.
func TestFollowUpEventKindIsOneSlotEnglishLabConversations(t *testing.T) {
	const week = `"from":"2026-12-07","to":"2026-12-13"`
	runFollowConversation(t, []followStep{
		{q: "failed logins last week", model: `{` + week + `,"login_failed":true,"answer":"count"}`,
			check: and(wantRange("2026-12-07", "2026-12-13"), wantEventKind(nil, false, false, true, ""))},
		{q: "only SELECT", model: `{"operations":["select"],"answer":"list"}`, follow: true, changed: []string{"event"}, kept: []string{"time"},
			check: and(wantRange("2026-12-07", "2026-12-13"), wantEventKind([]string{"select"}, false, false, false, ""), wantAnswer("count"))},
	})
	runFollowConversation(t, []followStep{
		{q: "failed logins last week", model: `{` + week + `,"login_failed":true,"answer":"count"}`,
			check: wantEventKind(nil, false, false, true, "")},
		{q: "what about user QS141T and DROP?", model: `{"users":["QS141T"],"operations":["drop"],"answer":"list"}`, follow: true, changed: []string{"user", "event"}, kept: []string{"time"},
			check: and(wantUsers("QS141T"), wantRange("2026-12-07", "2026-12-13"), wantEventKind([]string{"drop"}, false, false, false, ""))},
	})
	// The reverse: an operation question -> only failed logins.
	runFollowConversation(t, []followStep{
		{q: "How many SELECT statements last week?", model: `{"operations":["select"],` + week + `,"answer":"count"}`,
			check: wantEventKind([]string{"select"}, false, false, false, "")},
		{q: "only failed logins", model: `{"login_failed":true,"failed_only":true,"answer":"list"}`, follow: true, changed: []string{"event"}, kept: []string{"time"},
			check: and(wantRange("2026-12-07", "2026-12-13"), wantEventKind(nil, false, false, true, ""), wantAnswer("count"))},
	})
	// Who / where / when are separate slots: a user filter after an event kind keeps the kind, a new kind keeps the user.
	runFollowConversation(t, []followStep{
		{q: "How many DROP statements last week?", model: `{"operations":["drop"],` + week + `,"answer":"count"}`, check: wantOps("drop")},
		{q: "only for user QS141T", model: `{"users":["QS141T"],"answer":"list"}`, follow: true, changed: []string{"user"}, kept: []string{"time", "event"},
			check: and(wantUsers("QS141T"), wantEventKind([]string{"drop"}, false, false, false, ""))},
		{q: "and failed logins?", model: `{"login_failed":true,"answer":"list"}`, follow: true, changed: []string{"event"}, kept: []string{"time", "user"},
			check: and(wantUsers("QS141T"), wantEventKind(nil, false, false, true, ""))},
	})
	// "also the failed ones" narrows the SQL commands of the earlier question; it does not turn them into every failed statement.
	runFollowConversation(t, []followStep{
		{q: "How many DROP statements last week?", model: `{"operations":["drop"],` + week + `,"answer":"count"}`, check: wantOps("drop")},
		{q: "also the failed ones", model: `{"failed_only":true,"answer":"list"}`, follow: true, changed: []string{"event"}, kept: []string{"time"},
			check: wantEventKind([]string{"drop"}, true, false, false, "")},
	})
}

// The same conversations in Turkish.
func TestFollowUpEventKindIsOneSlotTurkishLabConversations(t *testing.T) {
	const week = `"from":"2026-12-07","to":"2026-12-13"`
	runFollowConversation(t, []followStep{
		{q: "geçen hafta başarısız girişler", model: `{` + week + `,"login_failed":true,"answer":"count"}`,
			check: and(wantRange("2026-12-07", "2026-12-13"), wantEventKind(nil, false, false, true, ""))},
		{q: "sadece SELECT", model: `{"operations":["select"],"answer":"list"}`, follow: true, changed: []string{"event"}, kept: []string{"time"},
			check: and(wantRange("2026-12-07", "2026-12-13"), wantEventKind([]string{"select"}, false, false, false, ""))},
	})
	runFollowConversation(t, []followStep{
		{q: "geçen hafta başarısız girişler", model: `{` + week + `,"login_failed":true,"answer":"count"}`,
			check: wantEventKind(nil, false, false, true, "")},
		{q: "peki QS141T kullanıcısı ve DROP?", model: `{"users":["QS141T"],"operations":["drop"],"answer":"list"}`, follow: true, changed: []string{"user", "event"}, kept: []string{"time"},
			check: and(wantUsers("QS141T"), wantEventKind([]string{"drop"}, false, false, false, ""))},
	})
	runFollowConversation(t, []followStep{
		{q: "geçen hafta kaç SELECT komutu çalıştırıldı?", model: `{"operations":["select"],` + week + `,"answer":"count"}`,
			check: wantEventKind([]string{"select"}, false, false, false, "")},
		{q: "sadece başarısız girişler", model: `{"login_failed":true,"failed_only":true,"answer":"list"}`, follow: true, changed: []string{"event"}, kept: []string{"time"},
			check: wantEventKind(nil, false, false, true, "")},
	})
}

// The group, member by member: every member the message grounds replaces the whole group.
func TestMergeFollowUpEventKindGroup(t *testing.T) {
	prev := assistantPlan{Operations: []string{"drop"}, SQLContains: []string{"DROP TABLE"}, FailedOnly: true, ViolationsOnly: true, LoginFailed: true, Sequence: "failed_then_success",
		Users: []string{"ATA"}, From: "2026-12-16", To: "2026-12-16", TimeOfDay: "off_hours", Sensitive: []string{"pii"}, MinRows: 5, AccountKind: "service", Dormant: true, Answer: "count"}
	for name, g := range map[string]assistantPlan{
		"operation":  {Operations: []string{"select"}},
		"sql phrase": {SQLContains: []string{"GRANT"}},
		"violations": {ViolationsOnly: true},
		"logins":     {LoginFailed: true},
		"sequence":   {Sequence: "failed_then_success"},
		"failed sql": {FailedOnly: true, Operations: []string{"select"}},
	} {
		m, info := mergeFollowUp(prev, g, "")
		if !slices.Equal(m.Operations, g.Operations) || !slices.Equal(m.SQLContains, g.SQLContains) || m.ViolationsOnly != g.ViolationsOnly || m.Sequence != g.Sequence ||
			m.LoginFailed != g.LoginFailed || m.FailedOnly != (g.FailedOnly && !g.LoginFailed && g.Sequence == "") {
			t.Errorf("%s: the whole group must be what the message grounds: %+v", name, m)
		}
		// the separate slots stay
		if !slices.Equal(m.Users, prev.Users) || m.From != prev.From || m.TimeOfDay != "off_hours" || !slices.Equal(m.Sensitive, prev.Sensitive) || m.MinRows != 5 || m.AccountKind != "service" || !m.Dormant {
			t.Errorf("%s: who/where/when slots must stay: %+v", name, m)
		}
		if !slices.Equal(info.Changed, []string{"event"}) {
			t.Errorf("%s: changed %v, want [event]", name, info.Changed)
		}
	}
	if m, info := mergeFollowUp(prev, assistantPlan{Users: []string{"ZEYNEP"}}, ""); !m.LoginFailed || !m.FailedOnly || len(m.Operations) != 1 || slices.Contains(info.Changed, "event") {
		t.Errorf("a message that grounds no event kind keeps the whole group: %+v %+v", m, info)
	}
}

// Lab build 16: "and the day before?" is RELATIVE to the earlier question's range. It grounded nothing, went to the plain model path and came back with an invented number.
func TestFollowUpTheDayBeforeIsRelativeToThePreviousRange(t *testing.T) {
	// followNow is Thursday 17 Dec: yesterday = 16 Dec.
	for _, c := range []struct {
		first, q string
		next     string // the day the follow-up reaches
	}{
		{"How many queries yesterday?", "and the day before?", "2026-12-15"},
		{"How many queries yesterday?", "and the day before that?", "2026-12-15"},
		{"How many queries yesterday?", "what about the previous day?", "2026-12-15"},
		{"How many queries yesterday?", "the day before?", "2026-12-15"},
		{"Dün kaç sorgu çalıştı?", "peki önceki gün?", "2026-12-15"},
		{"Dün kaç sorgu çalıştı?", "peki ondan önceki gün?", "2026-12-15"},
	} {
		runFollowConversation(t, []followStep{
			{q: c.first, model: `{"from":"2026-12-16","to":"2026-12-16","answer":"count"}`, check: wantRange("2026-12-16", "2026-12-16")},
			// whatever the model copied into the new message's plan (a range, nothing) is not used: the time comes from the rule
			{q: c.q, model: `{"from":"2026-12-16","to":"2026-12-16","answer":"list"}`, follow: true, changed: []string{"time"}, kept: nil,
				check: and(wantRange(c.next, c.next), wantAnswer("count"))},
		})
	}
	// A chain: each "day before" builds on the range the turn before reached.
	runFollowConversation(t, []followStep{
		{q: "How many queries yesterday?", model: `{"from":"2026-12-16","to":"2026-12-16","answer":"count"}`, check: wantRange("2026-12-16", "2026-12-16")},
		{q: "and the day before?", model: `{"answer":"list"}`, follow: true, changed: []string{"time"}, check: wantRange("2026-12-15", "2026-12-15")},
		{q: "and the day before that?", model: `{"answer":"list"}`, follow: true, changed: []string{"time"}, check: wantRange("2026-12-14", "2026-12-14")},
	})
	// Week and month: the calendar week / month before the one the earlier range starts in; the event kind and the user stay.
	runFollowConversation(t, []followStep{
		{q: "How many DROP statements last week?", model: `{"operations":["drop"],"from":"2026-12-07","to":"2026-12-13","answer":"count"}`, check: wantRange("2026-12-07", "2026-12-13")},
		{q: "and the week before?", model: `{"answer":"list"}`, follow: true, changed: []string{"time"}, kept: []string{"event"}, check: and(wantRange("2026-11-30", "2026-12-06"), wantOps("drop"))},
		{q: "peki önceki hafta?", model: `{"answer":"list"}`, follow: true, changed: []string{"time"}, kept: []string{"event"}, check: wantRange("2026-11-23", "2026-11-29")},
	})
	runFollowConversation(t, []followStep{
		{q: "How many DROP statements last month?", model: `{"operations":["drop"],"from":"2026-11-01","to":"2026-11-30","answer":"count"}`, check: wantRange("2026-11-01", "2026-11-30")},
		{q: "and the month before?", model: `{"answer":"list"}`, follow: true, changed: []string{"time"}, kept: []string{"event"}, check: wantRange("2026-10-01", "2026-10-31")},
		{q: "peki ondan önceki ay?", model: `{"answer":"list"}`, follow: true, changed: []string{"time"}, kept: []string{"event"}, check: wantRange("2026-09-01", "2026-09-30")},
	})
	runFollowConversation(t, []followStep{
		{q: "Bu hafta kaç olay?", model: `{"from":"2026-12-14","to":"2026-12-17","answer":"count"}`, check: wantRange("2026-12-14", "2026-12-17")},
		{q: "peki önceki ay?", model: `{"answer":"list"}`, follow: true, changed: []string{"time"}, check: wantRange("2026-11-01", "2026-11-30")},
	})
}

// "The day before yesterday" / "evvelsi gun" is absolute: two days back from today, whatever the earlier range was; and it does not read as plain "yesterday".
func TestDayBeforeYesterdayIsAbsolute(t *testing.T) {
	for _, q := range []string{"How many events the day before yesterday?", "evvelsi gün kaç olay vardı", "Evvelki gün kaç olay oldu?"} {
		if from, to, ok := questionTimeRange(q, followNow); !ok || from != "2026-12-15" || to != "2026-12-15" {
			t.Errorf("%q: %s..%s ok=%v", q, from, to, ok)
		}
	}
	runFollowConversation(t, []followStep{
		{q: "How many DROP statements last week?", model: `{"operations":["drop"],"from":"2026-12-07","to":"2026-12-13","answer":"count"}`, check: wantRange("2026-12-07", "2026-12-13")},
		{q: "and the day before yesterday?", model: `{"answer":"list"}`, follow: true, changed: []string{"time"}, kept: []string{"event"}, check: wantRange("2026-12-15", "2026-12-15")},
	})
	// "the day before" without an earlier plan is nothing to shift.
	if _, _, ok := relativeBeforeRange("the day before", nil, followNow); ok {
		t.Error("no earlier plan, no relative range")
	}
	if _, _, ok := relativeBeforeRange("the day before yesterday", &assistantPlan{From: "2026-12-16", To: "2026-12-16"}, followNow); ok {
		t.Error("day before yesterday is absolute")
	}
}

func TestShiftRangeBackWithATimeOfDay(t *testing.T) {
	loc := time.UTC
	f, to, ok := shiftRangeBack("2026-12-17 11:00:00", "2026-12-17 12:00:00", "day", loc)
	if !ok || f != "2026-12-16 11:00:00" || to != "2026-12-16 12:00:00" {
		t.Fatalf("%s %s %v", f, to, ok)
	}
	if f, to, ok = shiftRangeBack("2026-12-14", "2026-12-17", "day", loc); !ok || f != "2026-12-10" || to != "2026-12-13" {
		t.Fatalf("a four-day range moves back by its own length: %s %s", f, to)
	}
	if _, _, ok = shiftRangeBack("garbage", "x", "day", loc); ok {
		t.Fatal("garbage")
	}
}

// 1b: a follow-up that grounds nothing is not sent to the model: the pipeline says so (errFollowUpUnclear) and the chat answers with a fixed text and keeps the earlier plan.
func TestFollowUpThatGroundsNothingIsUnclear(t *testing.T) {
	prev := &assistantPlan{From: "2026-12-16", To: "2026-12-16", Answer: "count"}
	for _, q := range []string{"and then?", "and the one before?", "peki ya?", "also?"} {
		raw, _ := parseAssistantPlan(`{"answer":"list"}`, q, followNow)
		if plan, info, followed := resolveFollowUp(raw, q, followNow, prev); !followed || info != nil || plan.From != prev.From {
			t.Errorf("%q: followed=%v info=%v", q, followed, info)
		}
	}
	en := followUpUnclearText("en", "How many queries yesterday?")
	if en != "I could not tell what to change in the previous question (“How many queries yesterday?”). Say the period, user or operation, for example “and on 14 December?”" {
		t.Fatalf("EN: %s", en)
	}
	if tr := followUpUnclearText("tr", "Dün kaç sorgu?"); !strings.HasPrefix(tr, "Önceki soruda neyi değiştireceğinizi anlayamadım (“Dün kaç sorgu?”)") || !strings.Contains(tr, "peki 14 Aralık'ta?") {
		t.Fatalf("TR: %s", tr)
	}
}

// The chat handler side of 1b: no model request, the fixed text, the earlier plan kept and the audit path of the turn.
func TestRunDirectUnclearFollowUpIsFixedAndKeepsThePlan(t *testing.T) {
	prov := &fakeChatLLM{}
	var events []chatEvent
	ag := localAgentFor(prov, localChatTools(), followNow, &events)
	ag.compactLocal, ag.lang = true, "en"
	prev := &assistantPlan{From: "2026-12-16", To: "2026-12-16", Answer: "count", Users: []string{"QS141T"}}
	fu := &askFollowUp{Question: "How many queries yesterday?", Plan: prev}
	ans, handled, err := ag.runDirect(context.Background(), []chatMessage{{Role: "user", Content: "How many queries yesterday?"}, {Role: "assistant", Content: "44,644"}, {Role: "user", Content: "and then?"}}, fu,
		func(context.Context, string) (askResult, error) { return askResult{}, errFollowUpUnclear })
	if err != nil || !handled || len(prov.reqs) != 0 || ag.directPath != "direct_followup_unclear" || !strings.HasPrefix(ans.Text, "I could not tell what to change in the previous question") {
		t.Fatalf("handled=%v err=%v path=%q text=%q model requests=%d", handled, err, ag.directPath, ans.Text, len(prov.reqs))
	}
	if ans.DirectPlan == nil || ans.DirectPlan.From != "2026-12-16" || len(ans.DirectPlan.Users) != 1 || ans.DirectPlan == prev {
		t.Fatalf("the earlier plan is kept (as a copy): %+v", ans.DirectPlan)
	}
}

// D4 (lab 2026-12-17): "geri kalani ne olacak?" (the Turkish "and what about the rest?") was not an unclear follow-up: it got the generic plain answer while the English form got the fixed
// "I could not tell what to change" text. Every English cue has its Turkish forms, with and without the Turkish letters.
func TestTurkishFollowCuesHaveParityWithTheEnglishOnes(t *testing.T) {
	// English cue -> Turkish forms (as a user writes them, Turkish letters kept; the test also tries them folded).
	parity := map[string][]string{
		"and":        {"ve dün?", "bir de dün", "hem de dün", "bide ATA"},
		"also":       {"ayrıca ATA", "ek olarak ATA", "bunun yanında dün"},
		"but":        {"ama dün", "fakat dün", "ancak dün", "lakin dün"},
		"then":       {"o zaman dün", "sonra dün", "daha sonra dün", "ardından dün", "bu durumda dün"},
		"now":        {"şimdi dün?"},
		"only":       {"sadece DROP", "yalnız ATA", "yalnızca dün", "sırf ATA"},
		"same":       {"aynısı ATA için", "aynı kullanıcı için", "aynısını dün", "aynıları dün", "aynı şey dün", "aynı şekilde dün", "bunu da dün", "onu da dün"},
		"again":      {"tekrar?", "bir daha dün", "bir kez daha dün"},
		"or":         {"ya da dün", "yada dün", "veya dün", "yoksa dün", "ya dün?"},
		"what about": {"peki dün?", "peki ya geçen hafta?", "peki geri kalanı?", "geri kalanı ne olacak?", "geri kalan ne olacak", "geri kalanlar ne olacak?", "geri kalanları göster", "diğerleri ne olacak?", "diğeri ne olacak", "diğerlerini göster"},
		"how about":  {"peki ATA?", "ya ATA?"},
		"what if":    {"peki ya dün olsaydı?", "ya dün olursa?"},
		"just":       {"sadece bugün", "sırf bugün"},
	}
	for en, forms := range parity {
		if len(forms) == 0 {
			t.Fatalf("no Turkish form for %q", en)
		}
		for _, q := range forms {
			if !hasFollowCue(q) {
				t.Errorf("%q (Turkish form of %q) should have a cue", q, en)
			}
			if f := askFold(q); !hasFollowCue(f) {
				t.Errorf("%q (folded) should have a cue", f)
			}
		}
	}
	// The tail form: "<X> ne olacak?" / "<X> ne olur?" is "what about X?"; the bare question words are not.
	for _, q := range []string{"dün ne olacak?", "Ali için ne olacak", "o halde ne olur?", "geri kalanı ne olacak?"} {
		if !hasFollowCue(q) {
			t.Errorf("%q: the tail 'ne olacak / ne olur' is a follow-up", q)
		}
	}
	for _, q := range []string{"ne olur?", "ne olacak", "kaç olay oldu", "kalan disk ne kadar", "dijital rapor", "yeniden başlatma olayları nedir", "şu an kaç oturum var", "diğer kullanıcılar kimler"} {
		if hasFollowCue(q) {
			t.Errorf("%q must not have a cue", q)
		}
	}
}

// The unclear-follow-up answer: with an earlier plan, the Turkish "geri kalani ne olacak?" decides like "and what about the rest?" (a follow-up that states nothing to change), so the pipeline
// reports errFollowUpUnclear and the chat shows the fixed text, never a plain model answer.
func TestRestOfItIsAnUnclearFollowUpInBothLanguages(t *testing.T) {
	prev := &assistantPlan{Operations: []string{"drop"}, From: "2026-12-16", To: "2026-12-16", Answer: "count"}
	for _, q := range []string{"and what about the rest?", "geri kalanı ne olacak?", "geri kalani ne olacak?"} {
		raw, _ := parseAssistantPlan(`{"answer":"list"}`, q, followNow)
		questionHosts(&raw, q, followVocab)
		reconcilePlan(&raw, q, followVocab, followNow)
		plan, info, followed := resolveFollowUp(raw, q, followNow, prev)
		if !followed || info != nil || plan.From != prev.From {
			t.Errorf("%q: followed=%v info=%v plan=%+v", q, followed, info, plan)
		}
	}
	if got := followUpUnclearText("tr", "Dün kaç DROP vardı?"); !strings.Contains(got, "anlayamadım") {
		t.Fatalf("%s", got)
	}
}

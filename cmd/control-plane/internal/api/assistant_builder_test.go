// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// "Create with AI" (2.0.119): the six example sentences are in the UI dictionary (aiBuilder.{en,tr}.ts); each is passed through the REAL planner
// (the model output is simulated both as empty and as a typical plan, the guards are the question rules) and resolved to the expected report. So the example
// sentences cannot promise something the engine does not support.

func builderExamples(t *testing.T, lang string) map[string]string {
	t.Helper()
	b, err := os.ReadFile("../../../../ui/src/i18n/dictionaries/aiBuilder." + lang + ".ts")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "examples: {")
	if i < 0 {
		t.Fatal("examples bloğu yok")
	}
	blk := s[i : i+strings.Index(s[i:], "},")]
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^\s*(\w+): '((?:[^'\\]|\\.)*)',?$`).FindAllStringSubmatch(blk, -1) {
		out[m[1]] = strings.ReplaceAll(m[2], `\'`, `'`)
	}
	return out
}

type builderWant struct {
	report  []string // accepted report names (the TR rule path does not give the "read" operation type)
	group   string
	cmdCls  string
	sqlQ    string
	days    int
	model   string // the model's typical plan (JSON)
	failed  bool
	violate bool
	// concept: the concept filter key this example must produce + the report parameter and its value.
	concept, param, value string
}

var builderWants = map[string]builderWant{
	"ddl":    {report: []string{askRepAllSQL}, cmdCls: "~^(DCL|DDL)$", days: 7, model: `{"operations":["ddl","dcl"],"answer":"list"}`},
	"failed": {report: []string{askRepFailed}, group: "user", days: 7, model: `{"failed_only":true,"group_by":"user","answer":"top"}`, failed: true},
	"sens": {report: []string{askRepSelect, askRepAllSQL}, days: 30, model: `{"operations":["select"],"sensitive":["all"],"time_of_day":"off_hours","answer":"list"}`,
		concept: "offhours", param: "qs_off_hours", value: "=off_hours|8|19|1|Europe/Istanbul"},
	"rows": {report: []string{askRepAllSQL}, days: 30, model: `{"min_rows":100000,"answer":"list"}`,
		concept: "rows", param: "qs_rows", value: "=returned|100001"},
	"dormant": {report: []string{askRepAllSQL}, days: 30, model: `{"dormant":true,"answer":"list"}`,
		concept: "dormant", param: "qs_dormant", value: "=3"},
	"login": {report: []string{askRepAllSessions}, days: 7, model: `{"failed_only":true,"sequence":"failed_then_success","answer":"list"}`,
		concept: "sequence", param: "qs_login_seq", value: "=600"},
}

func TestAIBuilderExamplesPlan(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	vocab := askVocab{Users: []string{"ROOT", "ALI"}, Databases: []string{"ik", "crm"}, MinTime: now.AddDate(-1, 0, 0), MaxTime: now}
	for _, lang := range []string{"en", "tr"} {
		ex := builderExamples(t, lang)
		if len(ex) != 6 {
			t.Fatalf("%s: 6 örnek bekleniyordu, %d bulundu: %v", lang, len(ex), ex)
		}
		for key, want := range builderWants {
			q := ex[key]
			if q == "" {
				t.Fatalf("%s: %s örneği yok", lang, key)
			}
			for variant, content := range map[string]string{"rule": `{"answer":"list"}`, "model": want.model} {
				raw, err := parseAssistantPlan(content, q, now)
				if err != nil {
					t.Fatalf("%s/%s/%s: %v", lang, key, variant, err)
				}
				plan := resolvePlan(raw, vocab, time.UTC)
				var tf *askFilter
				for i := range plan.Filters {
					if plan.Filters[i].Key == "time" {
						tf = &plan.Filters[i]
					}
				}
				if tf == nil {
					t.Fatalf("%s/%s/%s: zaman süzgeci yok: %q → %+v", lang, key, variant, q, plan.Filters)
				}
				if d := int(tf.to.Sub(tf.from).Hours() / 24); d < want.days-1 || d > want.days+1 {
					t.Errorf("%s/%s/%s: aralık %d gün, beklenen ~%d (%s – %s)", lang, key, variant, d, want.days, tf.from, tf.to)
				}
				// Concept filters (the data comes from the DB: faked in the test).
				cf, _, notes := resolveConcepts(raw, conceptStub(tf.from, tf.to))
				plan.Filters = append(plan.Filters, cf...)
				if n := askUnsupportedNotes(q, plan, notes); len(n) != 0 {
					t.Errorf("%s/%s/%s: örnek, desteklenmeyen kavram içeriyor: %v", lang, key, variant, n)
				}
				rep := askReportFor(plan, nil, raw.GroupBy, tf.from, tf.to)
				m := map[string]string{}
				for _, p := range rep.Params {
					m[p.Key] = p.Value
				}
				if !slices.Contains(want.report, rep.Name) || rep.GroupBy != want.group || (want.cmdCls != "" && m["command_class"] != want.cmdCls) || (want.sqlQ != "" && m["sql_query"] != want.sqlQ) {
					t.Errorf("%s/%s/%s: %q → rapor %q group %q params %v", lang, key, variant, q, rep.Name, rep.GroupBy, m)
				}
				if want.concept != "" && (filterByKey(plan.Filters, want.concept) == nil || m[want.param] != want.value) {
					t.Errorf("%s/%s/%s: %q → %s süzgeci/%s parametresi yok: %v", lang, key, variant, q, want.concept, want.param, m)
				}
				if len(rep.Columns) == 0 {
					t.Errorf("%s/%s/%s: rapor sütunları boş", lang, key, variant)
				}
			}
		}
	}
}

// Demo sentences (concepts the engine cannot build) are not silently ignored: they carry a warning note.
func TestAskUnsupportedNotes(t *testing.T) {
	cases := map[string]string{
		"Sensitive tables read outside business hours":                      "business_hours",
		"Hassas tabloların mesai dışında okunması":                          "business_hours",
		"Bulk exports over 100,000 rows":                                    "row_count",
		"100.000 satırı aşan toplu dışa aktarmalar":                         "row_count",
		"Activity of dormant accounts":                                      "dormant",
		"Uykudaki hesapların etkinliği":                                     "dormant",
		"Schema changes without an approved change record":                  "change_record",
		"Onaylı değişiklik kaydı olmayan şema değişiklikleri":               "change_record",
		"Failed logins followed by a successful login from the same client": "sequence",
		"DDL changes by non-service accounts":                               "service_accounts",
		"Reads of sensitive data last week":                                 "sensitive",
	}
	for q, key := range cases {
		found := false
		for _, n := range askUnsupportedNotes(q, askPlan{}, nil) {
			if n.Key == key && n.Text.EN != "" && n.Text.TR != "" {
				found = true
			}
		}
		if !found {
			t.Errorf("%q: %s notu bekleniyordu, çıkan: %+v", q, key, askUnsupportedNotes(q, askPlan{}, nil))
		}
	}
	if n := askUnsupportedNotes("ROOT kullanıcısı son 7 günde ne yaptı", askPlan{}, nil); len(n) != 0 {
		t.Errorf("sıradan soru not almamalı: %+v", n)
	}
}

// Rule-based plan (no model): the operation type, failed, time and top dimension come from the question.
func TestAskRuleBasedPlan(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	p, err := askRuleBasedPlan("failed DROP TABLE statements in the last 7 days", now)
	if err != nil {
		t.Fatal(err)
	}
	if !p.FailedOnly || p.From == "" || len(p.SQLContains) == 0 {
		t.Fatalf("plan: %+v", p)
	}
	p, _ = askRuleBasedPlan("hello there", now)
	if p.Answer != "list" || p.From != "" || p.FailedOnly || len(p.Operations) != 0 {
		t.Fatalf("boş soru boş plan: %+v", p)
	}
}

// source/prompt: rounded in the saved report definition (JSONB, no migration) and only "ai" is accepted.
func TestReportDefinitionSourceRoundTrip(t *testing.T) {
	in := ReportDefinition{Name: "x", Source: ReportSourceAI, SourcePrompt: "son 7 gün DDL"}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out ReportDefinition
	if err := json.Unmarshal(b, &out); err != nil || out.Source != "ai" || out.SourcePrompt != "son 7 gün DDL" {
		t.Fatalf("round trip: %+v %v", out, err)
	}
	if b, _ := json.Marshal(ReportDefinition{Name: "y"}); strings.Contains(string(b), "source") {
		t.Fatalf("boş source JSON'a yazılmamalı: %s", b)
	}
	rm := &ReportManager{}
	def, err := rm.buildCreate(t.Context(), reportCreateInput{Name: "n", BaseReport: askRepAllSQL, Source: "ai", Prompt: strings.Repeat("a", 900)})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if def.Source != "ai" || len([]rune(def.SourcePrompt)) != 501 {
		t.Fatalf("create: %+v", def)
	}
	if _, err := rm.buildCreate(t.Context(), reportCreateInput{Name: "n", BaseReport: askRepAllSQL, Source: "human"}); err == nil {
		t.Fatal("geçersiz source reddedilmeli")
	}
}

func TestAskWhereText(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	raw, _ := parseAssistantPlan(`{"users":["ROOT"],"answer":"list"}`, "ROOT DROP TABLE son 7 gün", now)
	plan := resolvePlan(raw, askVocab{Users: []string{"ROOT"}, MinTime: now.AddDate(-1, 0, 0), MaxTime: now}, time.UTC)
	w := askWhereText(plan, nil)
	for _, want := range []string{"WHERE", "lower(db_user) IN ('root')", "sql_timestamp >= '2026-11-2", "DROP"} {
		if !strings.Contains(w, want) {
			t.Errorf("%q yok: %s", want, w)
		}
	}
	if strings.Contains(askWhereText(plan, map[string]bool{"user": true}), "db_user") {
		t.Error("kaldırılan süzgeç görünmemeli")
	}
}

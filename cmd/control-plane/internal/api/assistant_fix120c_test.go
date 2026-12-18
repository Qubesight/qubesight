// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// fix120-c: the "Create with AI" scope check. Every meaningful constraint in the sentence must be either an applied filter or a visible "Not applied" note;
// it is not silently dropped, nor replaced with a neighbouring concept (failed SQL).

func fix120Plan(t *testing.T, q, modelJSON string) (filterKeys, noteKeys []string, rep *AskReport, plan askPlan) {
	t.Helper()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	vocab := askVocab{Users: []string{"ROOT", "ALI"}, Databases: []string{"ik", "crm"}, MinTime: now.AddDate(-1, 0, 0), MaxTime: now}
	raw, err := parseAssistantPlan(modelJSON, q, now)
	if err != nil {
		t.Fatalf("%q: %v", q, err)
	}
	plan = resolvePlan(raw, vocab, time.UTC)
	askEnsureWindow(&plan, nil, now)
	var tf *askFilter
	for i := range plan.Filters {
		if plan.Filters[i].Key == "time" {
			tf = &plan.Filters[i]
		}
	}
	cf, _, notes := resolveConcepts(raw, conceptStub(tf.from, tf.to))
	plan.Filters = append(plan.Filters, cf...)
	for _, f := range plan.Filters {
		filterKeys = append(filterKeys, f.Key)
	}
	for _, n := range askUnsupportedNotes(q, plan, notes) {
		if n.Text.TR == "" || n.Text.EN == "" {
			t.Errorf("%q: not iki dilde olmalı: %+v", q, n)
		}
		noteKeys = append(noteKeys, n.Key)
	}
	sort.Strings(noteKeys)
	rep = askReportFor(plan, nil, raw.GroupBy, tf.from, tf.to)
	return
}

func TestBuilderNeverDropsAConstraintSilently(t *testing.T) {
	cases := []struct {
		q       string
		filters []string // filter keys that must be found
		notFilt []string // those that must not be found
		notes   []string // the exact note key set (ordered)
		report  string   // beklenen rapor ("" = denetleme)
		group   string
	}{
		// Lab record: f3 and e1 (2.0.119): they turned into failed SQL and were silently dropped.
		{"geçen hafta 5'ten fazla başarısız giriş yapan kullanıcılar", []string{"loginfailed"}, []string{"status"}, []string{"threshold"}, askRepLoginFailed, ""},
		{"gecen hafta 5 den fazla basarisiz giris yapan kullanicilar", []string{"loginfailed"}, []string{"status"}, []string{"threshold"}, askRepLoginFailed, ""},
		{"failed logins from a single client IP in the last 7 days", []string{"loginfailed"}, []string{"status"}, nil, askRepLoginFailed, "client"},
		{"More than 5 failed logins in the last 7 days", []string{"loginfailed"}, []string{"status"}, []string{"threshold"}, askRepLoginFailed, ""},
		{"Son 7 günde başarısız girişler", []string{"loginfailed"}, []string{"status"}, nil, askRepLoginFailed, ""},
		{"failed logins last week", []string{"loginfailed"}, []string{"status"}, nil, askRepLoginFailed, ""},
		{"failed login attempts >= 10 per client in the last 7 days", []string{"loginfailed"}, nil, []string{"threshold"}, askRepLoginFailed, ""},
		{"5+ failed logins last week", []string{"loginfailed"}, nil, []string{"threshold"}, askRepLoginFailed, ""},
		{"en az 3 başarısız giriş yapan istemciler son 7 gün", []string{"loginfailed"}, nil, []string{"threshold"}, askRepLoginFailed, ""},
		{"failed logins from a single user last 7 days", []string{"loginfailed"}, nil, nil, askRepLoginFailed, "user"},
		{"tek bir istemciden son 7 günde başarısız girişler", []string{"loginfailed"}, nil, nil, askRepLoginFailed, "client"},
		// Failed SQL is still failed SQL.
		{"başarısız SQL komutları son 7 gün", []string{"status"}, []string{"loginfailed"}, nil, askRepFailed, ""},
		{"Which users had the most failed statements in the last 7 days", []string{"status"}, []string{"loginfailed"}, nil, askRepFailed, "user"},
		{"top 5 users by failed statements last 7 days", []string{"status"}, nil, nil, askRepFailed, "user"},
		// The login word cannot stay without a filter.
		{"last 7 days login events", nil, []string{"loginfailed", "sequence"}, []string{"login"}, "", ""},
		{"successful logins in the last 30 days", nil, []string{"loginfailed"}, []string{"login"}, "", ""},
		{"oturum açma denemeleri son 7 gün", nil, nil, []string{"login"}, "", ""},
		// A login sequence is its own concept.
		{"Failed logins followed by a successful login from the same client in the last 7 days", []string{"sequence"}, []string{"loginfailed"}, nil, askRepAllSessions, ""},
		{"Başarısız girişleri izleyen başarılı giriş aynı istemciden son 7 gün", []string{"sequence"}, []string{"loginfailed"}, nil, askRepAllSessions, ""},
		// Threshold / single-same constraints.
		{"son 30 günde 100 binden fazla satır döndüren sorgular", []string{"rows"}, nil, nil, askRepAllSQL, ""},
		{"Statements that returned over 100,000 rows in the last 30 days", []string{"rows"}, nil, nil, askRepAllSQL, ""},
		{"at least 3 DROP TABLE statements by one user last 30 days", []string{"sql0"}, nil, []string{"threshold"}, "", ""},
		{"kullanıcı başına 10'dan fazla sorgu son 7 gün", nil, nil, []string{"threshold"}, "", ""},
		{"tek bir kullanıcının son 7 gündeki DELETE komutları", []string{"op"}, nil, []string{"single"}, "", ""},
		{"same server queries last 7 days", nil, nil, []string{"single"}, "", ""},
		{"queries from the same client more than 3 times last 7 days", nil, nil, []string{"sequence", "threshold"}, "", ""},
		// Ones that must not cause problems (no false alarm).
		{"DDL and DCL statements in the last 7 days", []string{"op"}, nil, nil, "", ""},
		{"Reads of sensitive tables outside business hours in the last 30 days", []string{"offhours", "sensitive"}, nil, nil, "", ""},
		{"DROP TABLE commands on weekends in the last 7 days", []string{"sql0", "offhours"}, nil, nil, "", ""},
		{"statements more than 7 days ago", nil, nil, nil, "", ""},
		{"queries in the last 24 hours", nil, nil, nil, "", ""},
		{"ROOT kullanıcısı son 7 günde ne yaptı", nil, nil, nil, "", ""},
		{"SELECT statements in the last 30 days", nil, nil, nil, "", ""},
	}
	if len(cases) < 25 {
		t.Fatalf("en az 25 cümle gerekir: %d", len(cases))
	}
	for _, c := range cases {
		// The rule path (no model) and a typical model plan saying "failed": both must give the same result.
		for variant, content := range map[string]string{"rule": `{"answer":"list"}`, "model": `{"failed_only":true,"answer":"list"}`} {
			fk, nk, rep, _ := fix120Plan(t, c.q, content)
			for _, k := range c.filters {
				if !slices.Contains(fk, k) {
					t.Errorf("%s %q: %s süzgeci yok: %v", variant, c.q, k, fk)
				}
			}
			for _, k := range c.notFilt {
				if slices.Contains(fk, k) {
					t.Errorf("%s %q: %s süzgeci olmamalı: %v", variant, c.q, k, fk)
				}
			}
			if c.notes == nil {
				c.notes = []string{}
			}
			if nk == nil {
				nk = []string{}
			}
			want := slices.Clone(c.notes)
			sort.Strings(want)
			// If the model says "failed" and there is no failed in the question (simple questions) the model variable only produces a filter difference: the note set must stay the same.
			if !slices.Equal(nk, want) {
				t.Errorf("%s %q: not anahtarları %v, beklenen %v", variant, c.q, nk, want)
			}
			if c.report != "" && rep.Name != c.report && variant == "rule" {
				t.Errorf("%q: rapor %q, beklenen %q", c.q, rep.Name, c.report)
			}
			if variant == "rule" && c.group != "" && rep.GroupBy != c.group {
				t.Errorf("%q: gruplama %q, beklenen %q", c.q, rep.GroupBy, c.group)
			}
		}
	}
}

// The failed login filter counts login rows: the base condition is not restricted to SQL execution, the condition is the same as the report's definition.
func TestLoginFailedFilterShape(t *testing.T) {
	_, _, rep, plan := fix120Plan(t, "failed logins last week", `{"answer":"list"}`)
	if bc := askBaseCond(plan, nil); bc != "" {
		t.Fatalf("giriş denemesi SQL yürütmesi değil, temel koşul boş olmalı: %q", bc)
	}
	f := filterByKey(plan.Filters, "loginfailed")
	if f == nil || !strings.Contains(f.cond, "SESSION_CONNECT") || !strings.Contains(f.cond, "LOGIN_FAILED") {
		t.Fatalf("giriş süzgeci raporun tanımını (loginFailedRaw) taşımalı: %+v", f)
	}
	if rep.Name != askRepLoginFailed {
		t.Fatalf("rapor: %s", rep.Name)
	}
	found := false
	for _, p := range rep.Params {
		if p.Key == "login_attempt" && p.Value == "=failed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("rapor login_attempt=failed taşımalı: %v", rep.Params)
	}
	if _, ok := askReportColumnsOK(rep.Name); !ok {
		t.Fatal("rapor sütunları boş")
	}
}

func askReportColumnsOK(name string) ([]string, bool) {
	c := askReportColumns(name)
	return c, len(c) > 0
}

// A single time in one answer: both ends in the same time zone, the zone's name in the label (lab: the start was written UTC 00:00, the end local 23:50).
func TestTimeFilterOneClock(t *testing.T) {
	ist, _ := time.LoadLocation("Europe/Istanbul")
	now := time.Date(2026, 11, 29, 23, 50, 12, 0, ist)
	plan := askPlan{}
	askEnsureWindow(&plan, nil, now)
	f := filterByKey(plan.Filters, "time")
	if f == nil {
		t.Fatal("zaman süzgeci yok")
	}
	want := regexp.MustCompile(`^Son 1 yıl · varsayılan, zaman belirtilmedi \(\d{1,2} \pL{3} \d{4} 03:00 – 29 Kas 2026 23:50 Europe/Istanbul\)$`)
	if !want.MatchString(f.Label.TR) || !strings.Contains(f.Label.EN, "Last 1 year · default, no time stated (") || !strings.HasSuffix(f.Label.EN, "29 Nov 2026 23:50 Europe/Istanbul)") {
		t.Fatalf("etiket tek saatte değil: %q / %q", f.Label.TR, f.Label.EN)
	}
	// An explicit range (the question's time) also states the zone.
	raw, _ := parseAssistantPlan(`{"answer":"list"}`, "last 7 days DROP TABLE", now)
	p := resolvePlan(raw, askVocab{MinTime: now.AddDate(-1, 0, 0), MaxTime: now}, ist)
	if tf := filterByKey(p.Filters, "time"); tf == nil || !strings.HasSuffix(tf.Label.TR, " Europe/Istanbul") {
		t.Fatalf("soru zamanı etiketi dilimi söylemeli: %+v", tf)
	}
}

// ---- alarm explanation fact check ----

const fix120Facts = `alert: {"rule":"off-hours","kind":"off_hours","title":"off hours access: QS_HANA1 @ hana-01","summary":"QS_HANA1 read hr.salary 12 times","event_count":12,"first_seen":"2026-11-27T18:41:53Z","evidence":{"asset":"hana-01","client_ip":"10.77.0.9","user":"QS_HANA1"}}
evidence: {"timeline":[{"id":"E1","time":"2026-11-27 18:41:53","user":"QS_HANA1","op":"DDL CREATE","objects":"hr.t_tmp","sql":"create table hr.t_tmp"},{"id":"T2","time":"2026-11-27 18:42:10","op":"DDL DROP","objects":"hr.t_tmp"}]}`

func TestAlertFactCheckDropsInventedFacts(t *testing.T) {
	corpus := strings.ToLower(fix120Facts)
	tmpl := alertExplanation{WhyItMatters: "tmpl why", NextSteps: []string{"tmpl step 1", "tmpl step 2"}}

	// Lab bug: a GRANT and "in the same session" claim that is not in the evidence. The sentence is dropped, the remaining sound sentence is kept.
	m := alertModelOut{
		Summary:      "QS_HANA1 read hr.salary 12 times outside business hours. In the same session it also ran GRANT statements.",
		WhyItMatters: "Off-hours access can mean a compromised account.",
		NextSteps:    []string{"Ask the user about the access.", "Review hr.t_tmp creation.", "Check 10.77.0.9 usage."},
	}
	out, note, err := alertApplyFactCheck(m, corpus, tmpl)
	if err != nil {
		t.Fatalf("sağlam cümle kalmalı: %v", err)
	}
	if strings.Contains(out.Summary, "GRANT") || !strings.Contains(out.Summary, "12 times") {
		t.Fatalf("GRANT cümlesi atılmalı, ilk cümle kalmalı: %q", out.Summary)
	}
	if note == nil || !strings.Contains(note.EN, "GRANT") || !strings.Contains(note.TR, "GRANT") {
		t.Fatalf("atılan olgu görünür notta olmalı: %+v", note)
	}

	// A single sentence and entirely made up: the explanation falls back to rule-based (error + note).
	for name, bad := range map[string]string{
		"verb":           "QS_HANA1 granted privileges and ran GRANT ALL on hr.salary.",
		"invented user":  "SCOTT_ADMIN read hr.salary 12 times.",
		"invented count": "QS_HANA1 read hr.salary 57 times.",
		"invented obj":   "QS_HANA1 dropped hr.payroll_2025.",
		"invented ip":    "The access came from 192.168.5.5.",
		"invented time":  "It happened at 03:12.",
	} {
		_, note, err := alertApplyFactCheck(alertModelOut{Summary: bad, WhyItMatters: "x", NextSteps: []string{"a", "b"}}, corpus, tmpl)
		if !errors.Is(err, errExplainUnsupported) || note == nil {
			t.Errorf("%s: %q uydurma olgu reddedilmeli (err=%v)", name, bad, err)
		}
	}

	// Correct facts pass: user, object, IP, number, time, verb are in the evidence.
	good := alertModelOut{Summary: "QS_HANA1 read hr.salary 12 times from 10.77.0.9; at 18:41 it ran CREATE and DROP on hr.t_tmp.", WhyItMatters: "Risky.", NextSteps: []string{"Check hr.t_tmp.", "Ask QS_HANA1."}}
	out, note, err = alertApplyFactCheck(good, corpus, tmpl)
	if err != nil || note != nil {
		t.Fatalf("doğru olgular reddedilmemeli: %v %+v", err, note)
	}
	if !strings.Contains(out.Summary, "18:41 UTC") {
		t.Fatalf("saatler UTC etiketi taşımalı: %q", out.Summary)
	}

	// A correct date in day.month.year form (written ISO in the facts) is not dropped; a date not in the facts is dropped.
	date := alertModelOut{Summary: "QS_HANA1 read hr.salary 12 times on 27.11.2026.", WhyItMatters: "Risky.", NextSteps: []string{"Check hr.t_tmp.", "Ask QS_HANA1."}}
	if _, note, err := alertApplyFactCheck(date, corpus, tmpl); err != nil || note != nil {
		t.Fatalf("olgulardaki tarih (27.11.2026 = 2026-11-27) reddedilmemeli: %v %+v", err, note)
	}
	date.Summary = "QS_HANA1 read hr.salary 12 times on 28.11.2026."
	if _, _, err := alertApplyFactCheck(date, corpus, tmpl); !errors.Is(err, errExplainUnsupported) {
		t.Fatalf("olgularda olmayan tarih reddedilmeli: %v", err)
	}
	// Facts written in the house date shape ("27 Nov 2026" / "27 Kas 2026", lower-cased corpus) support the same day.
	for _, house := range []string{"27 nov 2026 18:41", "27 kas 2026 18:41"} {
		hc := strings.ReplaceAll(corpus, "2026-11-27", house)
		date.Summary = "QS_HANA1 read hr.salary 12 times on 27.11.2026."
		if _, note, err := alertApplyFactCheck(date, hc, tmpl); err != nil || note != nil {
			t.Fatalf("house-shape fact date must support 27.11.2026: %v %+v", err, note)
		}
		date.Summary = "QS_HANA1 read hr.salary 12 times on 28.11.2026."
		if _, _, err := alertApplyFactCheck(date, hc, tmpl); !errors.Is(err, errExplainUnsupported) {
			t.Fatalf("a date missing from house-shape facts must be dropped: %v", err)
		}
	}

	// If "why it matters" is made up it falls back to the template text; made-up steps are dropped and completed with the template.
	m = alertModelOut{Summary: "QS_HANA1 read hr.salary 12 times.", WhyItMatters: "It then ran REVOKE on everything.", NextSteps: []string{"Drop hr.nothing_here.", "Ask 999 people."}}
	out, _, err = alertApplyFactCheck(m, corpus, tmpl)
	if err != nil || out.WhyItMatters != "tmpl why" || len(out.NextSteps) != 2 || out.NextSteps[0] != "tmpl step 1" {
		t.Fatalf("şablona dönüş: %v %+v", err, out)
	}
}

func TestAlertLabelUTCAndSentences(t *testing.T) {
	if got := alertLabelUTC("At 18:41 and 2026-11-27 18:42:10 and 09:00 UTC."); got != "At 18:41 UTC and 2026-11-27 18:42:10 UTC and 09:00 UTC." {
		t.Fatalf("etiket: %q", got)
	}
	s := explainSentences("QS read hr.salary 3 times. Then dropped 10.0.0.1! Done")
	if len(s) != 3 || !strings.Contains(s[0], "hr.salary") || !strings.Contains(s[1], "10.0.0.1") {
		t.Fatalf("cümleler: %q", s)
	}
}

// The prompt sent to the model contains "write only the facts" and the UTC instruction; the fact text is the union of the two requests.
func TestAlertPromptStatesFactsOnlyAndUTC(t *testing.T) {
	for _, sys := range []string{alertExplainSystemActivity, alertExplainSystemPlatform} {
		if !strings.Contains(sys, "State only what the facts") || !strings.Contains(sys, "UTC") {
			t.Fatalf("istem eksik: %s", sys)
		}
	}
	c := alertFactsCorpus(llm.Request{Messages: []llm.Message{{Role: "user", Content: "Hello QS_X"}}}, llm.Request{Messages: []llm.Message{{Role: "user", Content: "10.1.1.1"}}})
	if !strings.Contains(c, "qs_x") || !strings.Contains(c, "10.1.1.1") {
		t.Fatalf("corpus: %q", c)
	}
}

// L3 (2.0.124 local model test): three observed errors. The facts resemble real alarm facts.
const l3Facts508296 = `alert: {"rule":"qs124t-ra-everytime-empty","kind":"report_alert","title":"Rapor alarmı: x — rapor boş geldi","summary":"\"Tüm Aktivite (Özet)\" raporu 2026-11-30 18:05 – 2026-11-30 18:15 +03 aralığında çalıştırıldı: 0 satır döndü.","event_count":1,"first_seen":"2026-11-30t15:15:52z","last_seen":"2026-11-30t15:15:52z","evidence":{"condition":"empty","time_zone":"europe/istanbul","window_from":"2026-11-30t15:05:52z","window_to":"2026-11-30t15:15:52z"}}`
const l3Facts126976 = `alert: {"rule":"mesai dışı hassas veri erişimi","kind":"off_hours","title":"mesai dışı hassas erişim: qs_x → hxe.sales.customers","summary":"qs_x mesai dışında (08:00-19:00 dışı) hxe.sales.customers nesnesine 2 kez eriştti (select).","event_count":2,"evidence":{"business_hours":"08-19","executions":2,"first_seen":"2026-11-27 18:41:53.800","operations":["select"],"timezone":"europe/istanbul"}}`
const l3Facts126987 = `alert: {"rule":"onaysız değişiklik","kind":"change","title":"onaysız değişiklik: ali","summary":"ali onaysız 3 değişiklik yaptı (dcl grant, ddl create).","evidence":{"operations":["dcl grant","ddl create"],"executions":3}}`

func TestAlertFactCheckL3ObservedCases(t *testing.T) {
	tmpl := alertExplanation{WhyItMatters: "tmpl why", NextSteps: []string{"tmpl step 1", "tmpl step 2"}}
	// 508296: local time (+03) was labelled UTC -> the sentence is dropped, there is a visible note; the sound sentence (UTC time correct) stays.
	m := alertModelOut{
		Summary:      "Rapor 18:05 UTC - 18:15 UTC aralığında boş geldi. Rapor 15:05 UTC - 15:15 UTC aralığındaki kayıtları taradı.",
		WhyItMatters: "Boş sonuç beklenmedik olabilir.", NextSteps: []string{"Raporu açın.", "Filtreleri kontrol edin."}}
	out, note, err := alertApplyFactCheck(m, strings.ToLower(l3Facts508296), tmpl)
	if err != nil || note == nil {
		t.Fatalf("yanlış dilim etiketi atılmalı ve not olmalı: %v %+v", err, note)
	}
	if strings.Contains(out.Summary, "18:05") || !strings.Contains(out.Summary, "15:05 UTC") {
		t.Fatalf("18:05 UTC atılmalı, 15:05 UTC kalmalı: %q", out.Summary)
	}
	if !strings.Contains(note.TR, "18:05 UTC") {
		t.Fatalf("not atılan saat+dilimi söylemeli: %q", note.TR)
	}
	// A correct pair: local time with +03, and unlabelled local time is labelled with the zone name (not UTC).
	ok := alertModelOut{Summary: "Rapor 18:05 +03 ile 18:15 +03 arasında boş geldi.", WhyItMatters: "x", NextSteps: []string{"Saat 18:05 itibarıyla bakın.", "b"}}
	out, note, err = alertApplyFactCheck(ok, strings.ToLower(l3Facts508296), tmpl)
	if err != nil || note != nil {
		t.Fatalf("doğru dilim çifti geçmeli: %v %+v", err, note)
	}
	if strings.Contains(out.NextSteps[0], "UTC") || !strings.Contains(out.NextSteps[0], "18:05 (europe/istanbul)") {
		t.Fatalf("etiketsiz yerel saat UTC etiketi almamalı: %q", out.NextSteps[0])
	}

	// 126976: the rule times are local; "08:00 UTC-19:00 UTC" is rejected. A made-up rule name and a DCL ticket are rejected in the steps.
	f := strings.ToLower(l3Facts126976)
	bad := alertModelOut{Summary: "qs_x 08:00 UTC-19:00 UTC dışında hxe.sales.customers nesnesine 2 kez eriştti.", WhyItMatters: "Risk.", NextSteps: []string{"Mesai dışı erişimi onaylayın.", "Schema Tampering kuralını kontrol edin.", "DCL GRANT change ticket açın.", "Kullanıcıya sorun."}}
	_, note, err = alertApplyFactCheck(bad, f, tmpl)
	if !errors.Is(err, errExplainUnsupported) || note == nil {
		t.Fatalf("tek cümlelik yanlış dilimli özet tamamen atılmalı: %v", err)
	}
	good := alertModelOut{Summary: "qs_x mesai dışında hxe.sales.customers nesnesine 2 kez eriştti.", WhyItMatters: "Risk.", NextSteps: bad.NextSteps}
	out, note, err = alertApplyFactCheck(good, f, tmpl)
	if err != nil || note == nil {
		t.Fatalf("özet kalmalı, adımlar atılıp not düşmeli: %v %+v", err, note)
	}
	for _, st := range out.NextSteps {
		if strings.Contains(st, "Schema") || strings.Contains(st, "DCL") {
			t.Fatalf("uydurma ad içeren adım atılmalı: %q", st)
		}
	}
	if !strings.Contains(note.TR, "Schema Tampering") || !strings.Contains(note.TR, "DCL") {
		t.Fatalf("not atılan adları söylemeli: %q", note.TR)
	}
	// A rule name in the facts passes.
	named := alertModelOut{Summary: "qs_x 2 kez eriştti.", WhyItMatters: "Risk.", NextSteps: []string{"Mesai Dışı Hassas Veri Erişimi kuralını gözden geçirin.", "b"}}
	if _, note, err := alertApplyFactCheck(named, f, tmpl); err != nil || note != nil {
		t.Fatalf("olgudaki kural adı reddedilmemeli: %v %+v", err, note)
	}

	// 126987: a command class (DML) and verbs not in the evidence; lower-case class spelling is also caught.
	f = strings.ToLower(l3Facts126987)
	wrong := alertModelOut{Summary: "ali onaysız 3 değişiklik yaptı. DML UPDATE ve INSERT işlemleri de görüldü.", WhyItMatters: "Risk.", NextSteps: []string{"DML kayıtlarını inceleyin.", "Değişiklik kaydını doğrulayın."}}
	out, note, err = alertApplyFactCheck(wrong, f, tmpl)
	if err != nil || note == nil || strings.Contains(out.Summary, "DML") {
		t.Fatalf("DML cümlesi atılmalı: %v %q %+v", err, out.Summary, note)
	}
	if strings.Contains(strings.Join(out.NextSteps, " "), "DML") {
		t.Fatalf("DML adımı atılmalı: %v", out.NextSteps)
	}
	right := alertModelOut{Summary: "ali onaysız 3 değişiklik yaptı: DCL GRANT ve DDL CREATE.", WhyItMatters: "Risk.", NextSteps: []string{"DCL kayıtlarını inceleyin.", "b"}}
	if _, note, err := alertApplyFactCheck(right, f, tmpl); err != nil || note != nil {
		t.Fatalf("kanıttaki sınıflar reddedilmemeli: %v %+v", err, note)
	}
}

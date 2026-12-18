// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The action table (assistant_chat_action.go): a request to DO something to a product object is an action; a question about the data, or about how to do it, is not.
func TestDetectActionTable(t *testing.T) {
	yes := []struct {
		q      string
		class  actionClass
		object string
	}{
		// the two lab sentences (build 15)
		{"create an alert rule for failed logins", actCreate, "alert_rule"},
		{"başarısız girişler için bir uyarı kuralı oluştur", actCreate, "alert_rule"},
		// English
		{"Create an alert rule that fires on 5 failed logins in 10 minutes", actCreate, "alert_rule"},
		{"please add a new rule for DROP TABLE", actCreate, "alert_rule"},
		{"Can you set up an alert for privileged logins?", actCreate, "alert_rule"},
		{"I want to create an alert rule for off-hours reads", actCreate, "alert_rule"},
		{"For failed logins, make an alert", actCreate, "alert_rule"},
		{"disable the alert rule for failed logins", actChange, "alert_rule"},
		{"turn off the rule named login burst", actChange, "alert_rule"},
		{"change the severity of the failed login rule to high", actChange, "alert_rule"},
		{"mute these alerts", actChange, "alert_rule"},
		{"ignore the alerts from user svc_backup", actChange, "alert_rule"},
		{"delete the alert rule Login burst", actDelete, "alert_rule"},
		{"remove all rules", actDelete, "alert_rule"},
		{"create a report of failed logins in the last 7 days", actCreate, "report"},
		{"save this as a report", actCreate, "report"},
		{"delete the report Failed SQL", actDelete, "report"},
		{"schedule the report every Monday", actCreate, "report_delivery"},
		{"send me the failed login report by e-mail every morning", actCreate, "report_delivery"},
		{"open a ticket for user scott", actCreate, "person_ticket"},
		{"open tickets for the people behind these alerts", actCreate, "person_ticket"},
		{"set up masking for the SSN column", actCreate, "masking"},
		// Turkish
		{"Alarm kuralı kur", actCreate, "alert_rule"},
		{"yeni bir kural ekle", actCreate, "alert_rule"},
		{"uyarı kuralını devre dışı bırak", actChange, "alert_rule"},
		{"bu alarmları yoksay", actChange, "alert_rule"},
		{"alarm kuralını güncelle", actChange, "alert_rule"},
		{"alarm kurallarını sil", actDelete, "alert_rule"},
		{"Bir uyarı kuralı oluşturur musun?", actCreate, "alert_rule"},
		{"lütfen bir alarm kuralı oluşturabilir misin", actCreate, "alert_rule"},
		{"başarısız girişlerin raporunu oluştur", actCreate, "report"},
		{"raporu sil", actDelete, "report"},
		{"raporu her pazartesi gönder", actCreate, "report_delivery"},
		{"başarısız giriş raporunu zamanla", actCreate, "report_delivery"},
		{"scott için ticket aç", actCreate, "person_ticket"},
		{"maskeleme tanımla", actCreate, "masking"},
		// build 19: imperative sentences of the other objects count only when the verb leads
		{"create a backup", actCreate, "backup"},
		{"Add a user", actCreate, "user"},
		{"please delete the user scott", actDelete, "user"},
		{"add a data source", actCreate, "data_source"},
		{"kullanıcı ekle", actCreate, "user"},
		{"lisans yükle", actCreate, "license"},
		{"yeni bir yedek oluşturabilir misin", actCreate, "backup"},
	}
	for _, c := range yes {
		got, ok := detectAction(c.q)
		if !ok || got.Class != c.class || got.Object != c.object {
			t.Errorf("%q: got %+v ok=%v, want %s/%s", c.q, got, ok, c.class, c.object)
		}
	}
	no := []string{
		// data questions that name an object
		"how many alert rules fired last week?",
		"list reports",
		"show me the alert rules",
		"which alert rules are disabled?",
		"who deleted the report Failed SQL?",
		"who created the alert rule Login burst",
		"what changes were made to the alert rules last month",
		"how many failed logins did scott have yesterday",
		"did anyone delete a rule today?",
		"count the alerts from yesterday",
		"show the tickets that were opened last week",
		// how-to sentences whose verb is not an action verb, or that name no product object, stay questions (the how-to forms that DO name both are TestDetectHowToForms)
		"how do I find the report created by scott",
		// no object, or no action
		"what does an alert rule do?",
		"alert rules",
		"failed logins in the last 7 days",
		"explain what masking is",
		// Turkish
		"kaç alarm kuralı tetiklendi?",
		"alarm kurallarını listele",
		"raporları göster",
		"dün silinen raporlar",
		"hangi kullanıcı alarm kuralı ekledi",
		"alarm kurallarını nasıl listelerim",
		"başarısız girişler",
		"kural nedir",
		"bu kuralı kim sildi",
		"son hafta kural değişiklikleri",
	}
	for _, q := range no {
		if got, ok := detectAction(q); ok {
			t.Errorf("%q must not be an action, got %+v", q, got)
		}
	}
}

// The objects of the table stay true to the chat's write tools: every object that claims coverage names a tool that exists, and the tools cover nothing the table does not know.
func TestActionObjectsMatchTheChatWriteTools(t *testing.T) {
	var a *Assurance
	tools := map[string]bool{}
	for _, wt := range a.aiWriteTools() {
		tools[wt.Name] = true
	}
	named := map[string]bool{}
	for _, o := range actionObjects {
		if len(o.coverage) > 0 {
			if o.tool == "" || !tools[o.tool] {
				t.Errorf("object %s claims coverage through %q, which is not a chat write tool (%v)", o.key, o.tool, tools)
			}
			named[o.tool] = true
		} else if o.tool != "" {
			t.Errorf("object %s names tool %s but claims no coverage", o.key, o.tool)
		}
	}
	// update_alert_rule is the "change" half of alert_rule; every other write tool is named by exactly one object.
	for name := range tools {
		if name != "update_alert_rule" && !named[name] {
			t.Errorf("write tool %s has no object in the action table", name)
		}
	}
	if !tools["update_alert_rule"] || !actionObjects["alert_rule"].covered(actChange) || actionObjects["alert_rule"].covered(actDelete) {
		t.Errorf("alert rules: change is covered by update_alert_rule, delete by no tool")
	}
	for k, o := range actionObjects {
		if len(actionPaths[k]) == 0 || len(o.pathEN) != len(actionPaths[k]) {
			t.Errorf("object %s has no menu path", k)
		}
	}
}

// The menu paths come from the UI's own label keys: each key is still used by ui/src/lib/nav.ts (or is the group label) and the dictionary still says the same words.
func TestActionMenuPathsMatchTheNavSource(t *testing.T) {
	navB, err := os.ReadFile("../../../../ui/src/lib/nav.ts")
	if err != nil {
		t.Skipf("the UI sources are not next to the Go module: %v", err)
	}
	nav := string(navB)
	seen := map[string]bool{}
	for k, path := range actionPaths {
		for _, l := range path {
			if !strings.Contains(nav, "'"+l.key+"'") {
				t.Errorf("%s: label key %s is no longer used by ui/src/lib/nav.ts", k, l.key)
			}
			if seen[l.key] {
				continue
			}
			seen[l.key] = true
			last := l.key[strings.LastIndex(l.key, ".")+1:]
			for lang, want := range map[string]string{"en": l.en, "tr": l.tr} {
				b, err := os.ReadFile("../../../../ui/src/i18n/dictionaries/" + l.file + "." + lang + ".ts")
				if err != nil {
					t.Fatalf("dictionary %s.%s.ts: %v", l.file, lang, err)
				}
				re := regexp.MustCompile(`\b` + regexp.QuoteMeta(last) + `:\s*(['"])` + regexp.QuoteMeta(want) + `(['"])`)
				if !re.Match(b) {
					t.Errorf("%s.%s.ts no longer has %s: %q (the menu path of %s)", l.file, lang, last, want, k)
				}
			}
		}
	}
}

func TestActionHintTexts(t *testing.T) {
	en := actionHintText("en", actionRequest{Class: actCreate, Object: "alert_rule"})
	for _, w := range []string{"built-in local model", "Creating an alert rule is done on the product's own page", "Assurance Center → Alerts & Notifications → Rules", "external model"} {
		if !strings.Contains(en, w) {
			t.Errorf("EN hint lacks %q: %s", w, en)
		}
	}
	tr := actionHintText("tr", actionRequest{Class: actCreate, Object: "alert_rule"})
	for _, w := range []string{"Yerleşik yerel model", "Alarm kuralı oluşturmak ürünün kendi sayfasında yapılır", "Güvence Merkezi → Alarmlar ve Bildirim → Kurallar", "harici bir modelle"} {
		if !strings.Contains(tr, w) {
			t.Errorf("TR hint lacks %q: %s", w, tr)
		}
	}
	// Not covered by any chat tool: no promise about the external model (delete, masking).
	for _, r := range []actionRequest{{Class: actDelete, Object: "alert_rule"}, {Class: actDelete, Object: "report"}, {Class: actCreate, Object: "masking"}, {Class: actChange, Object: "report"}} {
		if s := actionHintText("en", r); strings.Contains(s, "external model") || !strings.Contains(s, "own page") {
			t.Errorf("%+v must point to the page only: %s", r, s)
		}
		if s := actionHintText("tr", r); strings.Contains(s, "harici") {
			t.Errorf("%+v TR must point to the page only: %s", r, s)
		}
	}
	if s := actionHintText("en", actionRequest{Class: actCreate, Object: "report_delivery"}); !strings.Contains(s, "Reports → Scheduled deliveries") || !strings.Contains(s, "external model") {
		t.Errorf("delivery hint: %s", s)
	}
	if s := actionHintText("tr", actionRequest{Class: actCreate, Object: "person_ticket"}); !strings.Contains(s, "Güvence Merkezi → Ticket'lar") || !strings.Contains(s, "Ticket oluşturmak") {
		t.Errorf("ticket hint: %s", s)
	}
}

// A data-query failure says it was the query and what to do; it is never the model provider's text.
func TestAskQueryFailedMapsMemoryAndTimeout(t *testing.T) {
	ctx := context.Background()
	mem := askQueryFailed(ctx, errors.New("code: 241, message: (total) memory limit exceeded: would use 3.5 GiB (MEMORY_LIMIT_EXCEEDED)"))
	l := locOfErr(mem)
	if !strings.Contains(l.EN, "memory limit") || !strings.Contains(l.EN, "narrow the time range") || !strings.Contains(l.TR, "zaman aralığını daraltıp") || strings.Contains(l.EN, "provider") {
		t.Fatalf("memory limit: %+v", l)
	}
	for _, e := range []error{errors.New("code: 159, message: Timeout exceeded: elapsed 120.4 seconds, maximum: 120. (TIMEOUT_EXCEEDED)"), context.DeadlineExceeded, errors.New("read tcp 192.0.2.1:9440: i/o timeout")} {
		l := locOfErr(askQueryFailed(ctx, e))
		if !strings.Contains(l.EN, "did not finish in time") || !strings.Contains(l.EN, "narrow the time range") || strings.Contains(l.EN, "provider") || !errors.Is(askQueryFailed(ctx, e), e) {
			t.Fatalf("timeout %v: %+v", e, l)
		}
	}
	other := locOfErr(askQueryFailed(ctx, errors.New("code: 60, message: Table does not exist")))
	if !strings.Contains(other.EN, "data query for this question failed") || !strings.Contains(other.EN, "Table does not exist") {
		t.Fatalf("other failure: %+v", other)
	}
	// Left alone: an error that has its own bilingual text, and the error of a cancelled turn.
	if got := askQueryFailed(ctx, errAskNoFilter); got != errAskNoFilter {
		t.Fatalf("typed error changed: %v", got)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	raw := errors.New("context canceled")
	if got := askQueryFailed(cctx, raw); got != raw {
		t.Fatalf("cancelled turn changed: %v", got)
	}
	if askQueryFailed(ctx, nil) != nil {
		t.Fatal("nil stays nil")
	}
}

// D3 (lab 2026-12-17): "How do I create a report?" went to the data pipeline (194 s, "10,842 events ... operation: CREATE") while its Turkish twin was handled. The how-to FORMS of an action request
// ("how do I / how can I / how to / where do I / can you show me how to / is there a way to ...", Turkish "nasil ... olustururum / eklerim / silerim", "nereden ...") are the same request asked as a
// question: they get the action hint (worded as a how-to); data questions that merely contain the same words never do.
func TestDetectHowToForms(t *testing.T) {
	yes := []struct {
		q      string
		class  actionClass
		object string
	}{
		// English
		{"How do I create a report?", actCreate, "report"},
		{"how can I create an alert rule", actCreate, "alert_rule"},
		{"How to create an alert rule?", actCreate, "alert_rule"},
		{"how should I add a rule for failed logins", actCreate, "alert_rule"},
		{"How would I set up masking for a column?", actCreate, "masking"},
		{"how do we delete a report", actDelete, "report"},
		{"How can I delete an alert rule?", actDelete, "alert_rule"},
		{"how do I disable the alert rule for failed logins", actChange, "alert_rule"},
		{"How do I turn off a rule?", actChange, "alert_rule"},
		{"how can I edit an alert rule", actChange, "alert_rule"},
		{"how can I schedule a report", actCreate, "report_delivery"},
		{"How do I send a report by e-mail every morning?", actCreate, "report_delivery"},
		{"how do I open a ticket for a user", actCreate, "person_ticket"},
		{"how do I quickly create a report", actCreate, "report"},
		{"where do I create a report?", actCreate, "report"},
		{"Where can I add an alert rule", actCreate, "alert_rule"},
		{"where to create a report", actCreate, "report"},
		{"where should I delete a rule", actDelete, "alert_rule"},
		{"can you show me how to create a report?", actCreate, "report"},
		{"Could you please tell me how to add an alert rule", actCreate, "alert_rule"},
		{"show me how to delete a report", actDelete, "report"},
		{"I don't know how to create a report", actCreate, "report"},
		{"I'd like to know how to set up an alert", actCreate, "alert_rule"},
		{"is there a way to create a report?", actCreate, "report"},
		{"What is the way to create an alert rule", actCreate, "alert_rule"},
		{"what are the steps to add a rule", actCreate, "alert_rule"},
		{"what do I need to do to create a report", actCreate, "report"},
		{"how does a user create a report", actCreate, "report"},
		{"quick question: how do I mute these alerts", actChange, "alert_rule"},
		{"Hi, how can I save this as a report?", actCreate, "report"},
		// Turkish (with and without the Turkish letters)
		{"Rapor nasıl oluştururum?", actCreate, "report"},
		{"rapor nasil olustururum", actCreate, "report"},
		{"nasıl rapor oluştururum", actCreate, "report"},
		{"Alarm kuralı nasıl oluşturulur?", actCreate, "alert_rule"},
		{"alarm kurali nasil olusturulur", actCreate, "alert_rule"},
		{"alarm kuralı nasıl oluştururum", actCreate, "alert_rule"},
		{"Nasıl alarm kuralı eklerim?", actCreate, "alert_rule"},
		{"yeni kural nasil eklenir", actCreate, "alert_rule"},
		{"raporu nasıl silerim", actDelete, "report"},
		{"alarm kuralı nasıl silinir?", actDelete, "alert_rule"},
		{"uyarı kuralını nasıl güncellerim", actChange, "alert_rule"},
		{"alarm kuralını nasıl devre dışı bırakırım", actChange, "alert_rule"},
		{"Nereden rapor oluştururum?", actCreate, "report"},
		{"nereden alarm kurali eklerim", actCreate, "alert_rule"},
		{"alarm kuralını nerede oluşturabilirim", actCreate, "alert_rule"},
		{"raporu nereden silebilirim", actDelete, "report"},
		{"maskeleme nasıl tanımlanır", actCreate, "masking"},
		{"scott için ticket nasıl açarım", actCreate, "person_ticket"},
		{"raporu her pazartesi nasıl gönderirim", actCreate, "report_delivery"},
		{"rapor oluşturmanın yolu nedir", actCreate, "report"},
	}
	yes = append(yes, []struct {
		q      string
		class  actionClass
		object string
	}{
		// build 19: how-to for every product object that has a screen (EN, TR with and without Turkish letters)
		{"How can I add a data source?", actCreate, "data_source"},
		{"Where do I delete a user?", actDelete, "user"},
		{"how do I create a user", actCreate, "user"},
		{"How do I add a role to a user?", actCreate, "role"},
		{"where can I change the licence", actChange, "license"},
		{"How do I upload a license?", actCreate, "license"},
		{"how do I create a backup", actCreate, "backup"},
		{"How can I take a backup?", actCreate, "backup"},
		{"how to configure notifications", actConfigure, "notification"},
		{"How do I set up an email notification channel?", actCreate, "notification"},
		{"how do I change the web certificate", actChange, "certificate"},
		{"how do I install a certificate", actCreate, "certificate"},
		{"How do I upload my own model?", actCreate, "model"},
		{"where do I remove a data source", actDelete, "data_source"},
		{"how do I configure the assistant model", actConfigure, "model"},
		{"Nereden kullanıcı eklerim?", actCreate, "user"},
		{"Nereden kullanici eklerim?", actCreate, "user"},
		{"Kullanıcı nasıl eklenir?", actCreate, "user"},
		{"kullanici nasil silerim", actDelete, "user"},
		{"nasıl veri kaynağı eklerim", actCreate, "data_source"},
		{"Nereden veri kaynagi ekleyebilirim", actCreate, "data_source"},
		{"lisansı nasıl değiştiririm", actChange, "license"},
		{"Nasıl yedek alırım?", actCreate, "backup"},
		{"yedek nasil olusturulur", actCreate, "backup"},
		{"nasıl bildirim kanalı eklerim", actCreate, "notification"},
		{"sertifikayı nasıl değiştirebilirim", actChange, "certificate"},
		{"modeli nereden yüklerim", actCreate, "model"},
		{"rol nasıl eklenir", actCreate, "role"},
	}...)
	if len(yes) < 25 {
		t.Fatal("the table must keep at least 25 positive sentences")
	}
	for _, c := range yes {
		got, ok := detectAction(c.q)
		if !ok || got.Class != c.class || got.Object != c.object || !got.HowTo {
			t.Errorf("%q: got %+v ok=%v, want %s/%s how-to", c.q, got, ok, c.class, c.object)
		}
	}
	no := []string{
		// English: data questions with the same words
		"How many alert rules fired today?",
		"how many reports were created last week",
		"how many times did scott create a report",
		"show reports created by user scott",
		"show me the alert rules that were deleted",
		"which users created tables today?",
		"which user deleted the report Failed SQL",
		"who created the alert rule Login burst",
		"what alert rules were added yesterday",
		"when was the report Failed SQL created",
		"where were the failed logins from?",
		"where did scott log in from",
		"how did scott delete the rule",
		"how often are reports created",
		"how much data does a report contain",
		"how many rules does the system have",
		"how long does it take to create a report",
		"how do I find the report created by scott",
		"how do I see who deleted a rule",
		"how can I list the alert rules",
		"where can I see the alerts from yesterday",
		"is there a rule that fires on DROP TABLE",
		"what is a report",
		"what is the best way to read the failed logins",
		"explain how many alerts fired",
		"list the reports created today",
		"count how many rules were deleted",
		"how to install the product",
		"failed logins by users who created tables",
		// build 19: data questions that name the new objects
		"How many alert rules fired today?",
		"Which users created tables today?",
		"show failed logins of user appuser1",
		"how many users were deleted last week",
		"which users removed a backup",
		"who changed the licence",
		"where do users log in from",
		"how many models were loaded",
		"users that create tables",
		"failed logins of user scott add",
		"where were the backups taken",
		// Turkish
		"kaç alarm kuralı oluşturuldu?",
		"dün kaç rapor silindi",
		"hangi kullanıcı alarm kuralı ekledi",
		"raporu kim nasıl oluşturdu",
		"scott raporu nasıl sildi",
		"alarm kuralları nerede tetiklendi",
		"raporlar nerede",
		"alarm kurallarını nasıl listelerim",
		"dün oluşturulan raporlar",
		"silinen alarm kuralları",
		"alarm kuralı nedir",
		"rapor nasıl çalışır",
		"kural neden tetiklendi",
		"başarısız girişler nereden geldi",
		"nasıl bir rapor var",
		"bu kural kaç kez çalıştı",
		"son hafta eklenen kurallar",
		"raporları göster",
		"nereden bağlandı scott",
		"kullanıcılar raporu nasıl kullandı",
		"Dün kaç sorgu çalıştı?",
		"hangi kullanıcı yedek aldı",
		"kullanıcılar nerede oturum açtı",
		"dün silinen kullanıcılar",
		"kullanıcı nerede silindi",
		"yedekler nereden alındı",
		"lisans nedir",
	}
	if len(no) < 25 {
		t.Fatal("the table must keep at least 25 negative sentences")
	}
	for _, q := range no {
		if got, ok := detectAction(q); ok {
			t.Errorf("%q must not be an action, got %+v", q, got)
		}
	}
}

// The how-to answer says where it is done (and that an external model can propose it when a write tool covers it) without the "cannot create" opener; the audit-side flag is set.
func TestHowToHintTextSaysWhereNotThatItCannot(t *testing.T) {
	r, ok := detectAction("How do I create a report?")
	if !ok || !r.HowTo {
		t.Fatalf("%+v %v", r, ok)
	}
	en := actionHintText("en", r)
	if !strings.HasPrefix(en, "Creating a report is done on the product's own page: Reports → Create with AI.") || strings.Contains(en, "cannot create") {
		t.Fatalf("%s", en)
	}
	tr := actionHintText("tr", actionRequest{Class: actCreate, Object: "report", HowTo: true})
	if !strings.HasPrefix(tr, "Rapor oluşturmak ürünün kendi sayfasında yapılır: Raporlar → AI ile oluştur.") || strings.Contains(tr, "oluşturamaz") {
		t.Fatalf("%s", tr)
	}
	// A plain request keeps its opener.
	if p := actionHintText("en", actionRequest{Class: actCreate, Object: "report"}); !strings.Contains(p, "cannot create or change things") {
		t.Fatalf("%s", p)
	}
}

// Build 19: a how-to question about something the action table has no fixed answer for goes to the plain answer, never to the data pipeline; data questions stay data.
func TestIsHowToQuestionPlainRoute(t *testing.T) {
	for _, q := range []string{
		"How do I rotate the encryption key?",
		"where can I change the language of the screen",
		"How to enable dark mode?",
		"how can we invite a colleague",
		"is there a way to change the language",
		"Şifreyi nasıl sıfırlarım?",
		"Sifreyi nasil sifirlarim",
		"Dili nereden değiştirebilirim?",
		"Dashboard nasıl oluşturulur",
	} {
		if !isHowToQuestion(q) {
			t.Errorf("%q must go to the plain answer", q)
		}
	}
	for _, q := range []string{
		"How many alert rules fired today?",
		"Which users created tables today?",
		"show failed logins of user appuser1",
		"how can I see which users dropped tables",
		"how do I find who deleted a table",
		"where do users log in from",
		"where did scott log in from",
		"how did the failed logins grow last week",
		"how many queries ran yesterday",
		"how do I list the DROP statements of this week",
		"What is a failed login?",
		"and how do I do that last week",
		"Dün kaç sorgu çalıştı?",
		"kullanıcılar nasıl bağlandı",
		"rapor nasıl çalışır",
		"nasıl bulurum",
		"son haftada hangi kullanıcılar nereden bağlandı",
		"Failed logins of user X",
	} {
		if isHowToQuestion(q) {
			t.Errorf("%q must stay a data question", q)
		}
	}
}

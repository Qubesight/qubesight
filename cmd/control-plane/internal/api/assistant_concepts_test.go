// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// 2.0.119 WP-E2: Q&A's concept filters (off-hours, sensitive, row count, service account, dormant, login sequence). These tests verify the planner
// and the SQL builder (ClickHouse is not run); query behaviour is in the lab steps (docs/testing/2.0.119/ai119-wpe2.md).

func TestDetectConcepts(t *testing.T) {
	cases := []struct {
		q    string
		want detectedConcepts
	}{
		{"Reads of sensitive tables outside business hours", detectedConcepts{TimeOfDay: conceptOffHours, Sensitive: []string{"all"}}},
		{"Hassas tabloların mesai dışında okunması", detectedConcepts{TimeOfDay: conceptOffHours, Sensitive: []string{"all"}}},
		{"hassas veriye mesai saatleri dışında erişenler", detectedConcepts{TimeOfDay: conceptOffHours, Sensitive: []string{"all"}}},
		{"çalışma saatleri dışında yapılan DDL", detectedConcepts{TimeOfDay: conceptOffHours}},
		{"DDL statements after hours", detectedConcepts{TimeOfDay: conceptOffHours}},
		{"Hafta sonu yapılan silme işlemleri", detectedConcepts{TimeOfDay: conceptWeekend}},
		{"DELETE statements on weekends", detectedConcepts{TimeOfDay: conceptWeekend}},
		{"Mesai içinde yapılan GRANT komutları", detectedConcepts{TimeOfDay: conceptBusiness}},
		{"GRANT during business hours", detectedConcepts{TimeOfDay: conceptBusiness}},
		{"Kişisel veri tablolarını okuyanlar", detectedConcepts{Sensitive: []string{"pii"}}},
		{"Reads of personal data", detectedConcepts{Sensitive: []string{"pii"}}},
		{"Kart numarası içeren tablolara erişim", detectedConcepts{Sensitive: []string{"pci"}}},
		{"access to credit card tables", detectedConcepts{Sensitive: []string{"pci"}}},
		{"PCI DSS kapsamındaki tablolar", detectedConcepts{Sensitive: []string{"pcidss"}}},
		{"hassas kart verileri", detectedConcepts{Sensitive: []string{"pci"}}},
		{"KVKK ve GDPR kapsamındaki veriler", detectedConcepts{Sensitive: []string{"kvkk", "gdpr"}}},
		{"Servis hesabı olmayanların DDL komutları", detectedConcepts{Accounts: conceptAcctNonService}},
		{"DDL by non-service accounts", detectedConcepts{Accounts: conceptAcctNonService}},
		{"Servis hesaplarının yaptığı DDL", detectedConcepts{Accounts: conceptAcctService}},
		{"Activity of dormant accounts", detectedConcepts{Dormant: true}},
		{"Uykudaki hesapların etkinliği", detectedConcepts{Dormant: true}},
		{"Uzun süredir kullanılmayan hesaplar", detectedConcepts{Dormant: true}},
		{"Failed logins followed by a successful login from the same client", detectedConcepts{Sequence: conceptSeqFailedOK}},
		{"Başarısız girişleri izleyen, aynı istemciden başarılı giriş", detectedConcepts{Sequence: conceptSeqFailedOK}},
		{"Başarısız giriş denemelerinin ardından başarılı oturum açan istemciler", detectedConcepts{Sequence: conceptSeqFailedOK}},
		{"ROOT kullanıcısı son 7 günde ne yaptı", detectedConcepts{}},
		{"failed logins last week", detectedConcepts{}},
		{"Which tables are accessed the most?", detectedConcepts{}},
	}
	for _, c := range cases {
		got := detectConcepts(c.q)
		if got.MinRows != 0 {
			t.Errorf("%q: satır eşiği beklenmiyordu: %d", c.q, got.MinRows)
		}
		got.MinRows, got.RowsKind = 0, ""
		if got.TimeOfDay != c.want.TimeOfDay || !slices.Equal(got.Sensitive, c.want.Sensitive) || got.Accounts != c.want.Accounts || got.Dormant != c.want.Dormant || got.Sequence != c.want.Sequence {
			t.Errorf("%q → %+v, beklenen %+v", c.q, got, c.want)
		}
	}
}

func TestParseRowThreshold(t *testing.T) {
	cases := []struct {
		q    string
		min  int64
		kind string
	}{
		{"Bulk exports over 100,000 rows", 100001, rowKindReturned},
		{"100.000 satırı aşan toplu dışa aktarmalar", 100001, rowKindReturned},
		{"Statements that returned over 100,000 rows in the last 30 days", 100001, rowKindReturned},
		{"Son 30 günde 100 binden fazla satır döndüren sorgular", 100001, rowKindReturned},
		{"queries reading at least 50k rows", 50000, rowKindReturned},
		{"1.5 million rows or more", 1500000, rowKindAny},
		{"1 milyon satırdan fazla", 1000001, rowKindAny},
		{"deleted more than 1,000 rows in the last 7 days", 1001, rowKindAffected},
		{"1000'den fazla satırı silen kullanıcılar", 1001, rowKindAffected},
		{"statements over 100000 records", 100001, rowKindAny},
		{"rows over 100k", 100001, rowKindAny},
		// not a row count
		{"last 30 days of rows", 0, ""},
		{"in the last 30 days queries", 0, ""},
		{"30 days of rows returned", 0, ""},
		{"fewer than 100 rows", 0, ""},
		{"son 10 kayıt", 0, ""},
		{"show the last 5 records of ROOT", 0, ""},
		{"statements returning 100000 rows", 0, ""},
		{"Bulk exports", 0, ""},
		{"DROP TABLE statements", 0, ""},
	}
	for _, c := range cases {
		min, kind := parseRowThreshold(askFold(c.q))
		if min != c.min || kind != c.kind {
			t.Errorf("%q → %d %q, beklenen %d %q", c.q, min, kind, c.min, c.kind)
		}
	}
}

// The same concepts come out whether the model gives nothing (rule based) or gives a typical Gemma plan; a model field the question does not confirm is dropped.
func TestConceptPlanModelAndRules(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	q := "Hassas tabloların mesai dışında okunması son 30 günde"
	for name, content := range map[string]string{
		"rule":  `{"answer":"list"}`,
		"model": `{"operations":["select"],"sensitive":["all"],"time_of_day":"off_hours","answer":"list"}`,
	} {
		p, err := parseAssistantPlan(content, q, now)
		if err != nil || p.TimeOfDay != conceptOffHours || !slices.Equal(p.Sensitive, []string{"all"}) {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	// Fields the model made up: dropped if they are not in the question.
	p, err := parseAssistantPlan(`{"time_of_day":"weekend","sensitive":["pci"],"min_rows":5000,"account_kind":"service","dormant":true,"sequence":"failed_then_success","answer":"list"}`,
		"ROOT kullanıcısı son 7 günde ne yaptı", now)
	if err != nil || p.hasConcepts() || p.RowsKind != "" {
		t.Errorf("uydurulan alanlar atılmalı: %+v %v", p, err)
	}
	// In a login sequence "failed" is not an SQL filter.
	p, _ = parseAssistantPlan(`{"failed_only":true,"answer":"list"}`, "Failed logins followed by a successful login from the same client", now)
	if p.FailedOnly || p.Sequence == "" {
		t.Errorf("sequence: %+v", p)
	}
	// Existing plans do not change: a question without concepts returns with the same fields.
	p, _ = parseAssistantPlan(`{"users":["ROOT"],"sql_contains":["DROP TABLE"],"answer":"when"}`, "ROOT ne zaman drop table yapmış?", now)
	if p.hasConcepts() || p.Answer != "when" || len(p.Users) != 1 {
		t.Errorf("kavramsız plan bozuldu: %+v", p)
	}
}

// bindCount: the number of "?" outside quotes ("(?i)" in regular expression constants is not a placeholder).
func bindCount(cond string) int {
	n, inQ, esc := 0, false, false
	for _, r := range cond {
		switch {
		case esc:
			esc = false
		case r == '\\' && inQ:
			esc = true
		case r == '\'':
			inQ = !inQ
		case r == '?' && !inQ:
			n++
		}
	}
	return n
}

func conceptStub(from, to time.Time) askConcepts {
	return askConcepts{
		OffHours:     askOffHoursCfg{Start: 8, End: 19, WeekdaysOnly: true, TZ: "Europe/Istanbul"},
		SensKeys:     map[string][]string{"sens.all": {"hr\x1fsalary", "hr\x1fpersonel"}, "class.pci": {"shop\x1fcards"}, "class.pii": {"hr\x1fpersonel"}},
		Service:      []string{"svc_app", "SVC_ETL"},
		ServiceWired: true,
		Dormant:      []string{"eski.hesap", "ali"},
		From:         from, To: to,
	}
}

func filterByKey(fs []askFilter, key string) *askFilter {
	for i := range fs {
		if fs[i].Key == key {
			return &fs[i]
		}
	}
	return nil
}

// Sentence -> plan -> filter -> report: every concept produces the same filter and report parameter in both the rule-based and the model plan; no note appears.
func TestConceptSentencesToReport(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	vocab := askVocab{Users: []string{"ROOT", "ALI"}, MinTime: now.AddDate(-1, 0, 0), MaxTime: now}
	cases := []struct {
		q, model string
		key      string
		report   []string
		param    string
		value    string
		cmd      string // beklenen command_class parametresi ("" = aranmaz)
	}{
		{"Reads of sensitive tables outside business hours in the last 30 days", `{"operations":["select"],"sensitive":["all"],"time_of_day":"off_hours","answer":"list"}`,
			"offhours", []string{askRepSelect}, "qs_off_hours", "=off_hours|8|19|1|Europe/Istanbul", ""},
		{"Son 30 günde hassas tabloların mesai dışında okunması", `{"operations":["select"],"sensitive":["all"],"time_of_day":"off_hours","answer":"list"}`,
			"sensitive", []string{askRepSelect, askRepAllSQL}, "qs_sensitive", "=sens.all", ""},
		{"Hafta sonu yapılan DDL komutları son 30 günde", `{"operations":["ddl"],"time_of_day":"weekend","answer":"list"}`,
			"offhours", []string{askRepDDL}, "qs_off_hours", "=weekend|8|19|1|Europe/Istanbul", ""},
		{"GRANT commands during business hours last 7 days", `{"operations":["grant"],"time_of_day":"business_hours","answer":"list"}`,
			"offhours", []string{askRepDCL}, "qs_off_hours", "=business_hours|8|19|1|Europe/Istanbul", ""},
		{"Reads of card numbers last 7 days", `{"operations":["select"],"sensitive":["pci"],"answer":"list"}`,
			"sensitive", []string{askRepSelect}, "qs_sensitive", "=class.pci", ""},
		{"Statements that returned over 100,000 rows in the last 30 days", `{"min_rows":100000,"answer":"list"}`,
			"rows", []string{askRepAllSQL}, "qs_rows", "=returned|100001", ""},
		{"Son 30 günde 100 binden fazla satır döndüren sorgular", `{"min_rows":100000,"answer":"list"}`,
			"rows", []string{askRepAllSQL}, "qs_rows", "=returned|100001", ""},
		{"DDL changes by non-service accounts in the last 7 days", `{"operations":["ddl"],"account_kind":"non_service","answer":"list"}`,
			"accounts", []string{askRepDDL}, "qs_accounts", "=non_service", ""},
		{"Son 7 günde servis hesabı olmayanların yaptığı DDL ve DCL komutları", `{"operations":["ddl","dcl"],"account_kind":"non_service","answer":"list"}`,
			"accounts", []string{askRepAllSQL}, "qs_accounts", "=non_service", "~^(DCL|DDL)$"},
		{"Activity of dormant accounts in the last 30 days", `{"dormant":true,"answer":"list"}`,
			"dormant", []string{askRepAllSQL}, "qs_dormant", "=3", ""},
		{"Son 30 günde uykudaki hesapların etkinliği", `{"dormant":true,"answer":"list"}`,
			"dormant", []string{askRepAllSQL}, "qs_dormant", "=3", ""},
		{"Failed logins followed by a successful login from the same client in the last 7 days", `{"failed_only":true,"sequence":"failed_then_success","answer":"list"}`,
			"sequence", []string{askRepAllSessions}, "qs_login_seq", "=600", ""},
		{"Son 7 günde başarısız girişleri izleyen, aynı istemciden başarılı giriş", `{"sequence":"failed_then_success","answer":"list"}`,
			"sequence", []string{askRepAllSessions}, "qs_login_seq", "=600", ""},
	}
	for _, c := range cases {
		for variant, content := range map[string]string{"rule": `{"answer":"list"}`, "model": c.model} {
			raw, err := parseAssistantPlan(content, c.q, now)
			if err != nil {
				t.Fatalf("%s/%s: %v", c.q, variant, err)
			}
			plan := resolvePlan(raw, vocab, time.UTC)
			var tf *askFilter
			for i := range plan.Filters {
				if plan.Filters[i].Key == "time" {
					tf = &plan.Filters[i]
				}
			}
			if tf == nil {
				t.Fatalf("%s/%s: zaman süzgeci yok", c.q, variant)
			}
			cf, hints, notes := resolveConcepts(raw, conceptStub(tf.from, tf.to))
			if len(notes) != 0 {
				t.Errorf("%s/%s: not beklenmiyordu: %+v", c.q, variant, notes)
			}
			if len(hints) == 0 && c.key != "accounts" {
				t.Errorf("%s/%s: ipucu (kapsam/tanım) yok", c.q, variant)
			}
			plan.Filters = append(plan.Filters, cf...)
			f := filterByKey(plan.Filters, c.key)
			if f == nil || f.Label.TR == "" || f.Label.EN == "" || f.cond == "" {
				t.Fatalf("%s/%s: %q süzgeci yok: %+v", c.q, variant, c.key, plan.Filters)
			}
			if n := askUnsupportedNotes(c.q, plan, nil); len(n) != 0 {
				t.Errorf("%s/%s: desteklenen kavram not aldı: %+v", c.q, variant, n)
			}
			// One argument for every "?" (parameterised; user text does not enter SQL).
			if n := bindCount(f.cond); n != len(f.args) {
				t.Errorf("%s/%s: %d yer tutucu, %d argüman: %s", c.q, variant, n, len(f.args), f.cond)
			}
			rep := askReportFor(plan, nil, raw.GroupBy, tf.from, tf.to)
			if !slices.Contains(c.report, rep.Name) {
				t.Errorf("%s/%s: rapor %q, beklenen %v", c.q, variant, rep.Name, c.report)
			}
			m := map[string]string{}
			for _, p := range rep.Params {
				m[p.Key] = p.Value
			}
			if m[c.param] != c.value {
				t.Errorf("%s/%s: %s = %q, beklenen %q (%v)", c.q, variant, c.param, m[c.param], c.value, m)
			}
			if c.cmd != "" && m["command_class"] != c.cmd {
				t.Errorf("%s/%s: command_class %q", c.q, variant, m["command_class"])
			}
			if c.key == "sequence" {
				if filterByKey(plan.Filters, "status") != nil {
					t.Errorf("%s/%s: başarısız SQL süzgeci giriş dizisiyle çakışmamalı", c.q, variant)
				}
				if askBaseCond(plan, nil) != "" {
					t.Errorf("sequence: temel koşul SQL yürütmeleri olmamalı")
				}
			}
		}
	}
}

func TestConceptUnsupportedWhenNotWired(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	q := "DDL changes by non-service accounts in the last 7 days"
	raw, _ := parseAssistantPlan(`{"operations":["ddl"],"account_kind":"non_service","answer":"list"}`, q, now)
	c := conceptStub(now.AddDate(0, 0, -7), now)
	c.ServiceWired = false
	cf, _, notes := resolveConcepts(raw, c)
	if len(cf) != 0 || len(notes) != 1 || notes[0].Key != "service_accounts" || !strings.Contains(notes[0].Text.EN, "directory is not connected") || !strings.Contains(notes[0].Text.TR, "dizini bağlı değil") {
		t.Fatalf("dizin yokken uygulanmadı notu bekleniyordu: %+v %+v", cf, notes)
	}
	out := askUnsupportedNotes(q, askPlan{}, notes)
	if len(out) != 1 || out[0].Key != "service_accounts" || !strings.Contains(out[0].Text.EN, "directory") {
		t.Fatalf("özel metin kullanılmalı: %+v", out)
	}
	// Dizin hata verirse de not.
	c.ServiceWired, c.ServiceErr = true, errors.New("boom")
	if cf, _, notes = resolveConcepts(raw, c); len(cf) != 0 || len(notes) != 1 {
		t.Fatalf("dizin hatası: %+v %+v", cf, notes)
	}
	// If there is no service account the filter is a no-op but a hint says so.
	c.ServiceErr, c.Service = nil, nil
	cf, hints, notes := resolveConcepts(raw, c)
	if len(cf) != 1 || cf[0].cond != "1" || len(notes) != 0 || len(hints) == 0 {
		t.Fatalf("boş dizin: %+v %+v %+v", cf, hints, notes)
	}
	// The default (never connected) state: at package level.
	SetServiceAccountLister(nil)
	if _, wired, _, _ := serviceAccountNames(context.Background()); wired {
		t.Fatal("bağlanmamış dizin 'bağlı' görünmemeli")
	}
	SetServiceAccountLister(ServiceAccountFunc(func(context.Context) ([]string, error) { return []string{"A", "a", " b ", ""}, nil }))
	defer SetServiceAccountLister(nil)
	names, wired, capped, err := serviceAccountNames(context.Background())
	if !wired || capped || err != nil || !slices.Equal(names, []string{"A", "b"}) {
		t.Fatalf("adlar: %v %v %v %v", names, wired, capped, err)
	}
}

func TestUnsupportedNotesStayForUnsupportedConcepts(t *testing.T) {
	// Change records are deliberately not supported; an upper bound ("fewer than N rows") and an unnumbered "bulk" also get a note.
	for q, key := range map[string]string{
		"Schema changes without an approved change record":    "change_record",
		"Onaylı değişiklik kaydı olmayan şema değişiklikleri": "change_record",
		"queries returning fewer than 100 rows":               "row_count",
		"Bulk exports":                                        "row_count",
		"reads at night":                                      "business_hours",
	} {
		now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
		raw, _ := parseAssistantPlan(`{"answer":"list"}`, q, now)
		cf, _, _ := resolveConcepts(raw, conceptStub(now.AddDate(0, 0, -7), now))
		plan := askPlan{Filters: cf}
		found := false
		for _, n := range askUnsupportedNotes(q, plan, nil) {
			found = found || n.Key == key
		}
		if !found {
			t.Errorf("%q: %s notu bekleniyordu", q, key)
		}
	}
	// Even if the user removes the filter chip the concept does not become "not applied" (it entered the plan).
	plan := askPlan{Filters: []askFilter{{Key: "offhours"}}}
	if n := askUnsupportedNotes("mesai dışı DDL", plan, nil); len(n) != 0 {
		t.Errorf("uygulanan kavram not almamalı: %+v", n)
	}
}

func TestOffHoursCondTimezone(t *testing.T) {
	cfg := askOffHoursCfg{Start: 8, End: 19, WeekdaysOnly: true, TZ: "Europe/Istanbul"}
	cond, args := askOffHoursCond(conceptOffHours, cfg)
	if strings.Contains(cond, "Istanbul") || bindCount(cond) != len(args) || len(args) != 5 {
		t.Fatalf("saat dilimi parametre olmalı: %s %v", cond, args)
	}
	for i, want := range []any{"Europe/Istanbul", 8, "Europe/Istanbul", 19, "Europe/Istanbul"} {
		if args[i] != want {
			t.Errorf("arg %d = %v, beklenen %v", i, args[i], want)
		}
	}
	for _, want := range []string{"toHour(toTimeZone(sql_timestamp, ?)) < ?", ">= ?", "toDayOfWeek(sql_timestamp, 0, ?) > 5"} {
		if !strings.Contains(cond, want) {
			t.Errorf("%q yok: %s", want, cond)
		}
	}
	// If the weekday setting is off the weekend is not counted as off-hours (the same as the alarm rule).
	cfg.WeekdaysOnly = false
	cond, args = askOffHoursCond(conceptOffHours, cfg)
	if strings.Contains(cond, "toDayOfWeek") || len(args) != 4 {
		t.Errorf("hafta içi kapalı: %s %v", cond, args)
	}
	// The weekend mode is Saturday-Sunday regardless of the setting.
	if c, a := askOffHoursCond(conceptWeekend, cfg); c != "toDayOfWeek(sql_timestamp, 0, ?) > 5" || len(a) != 1 {
		t.Errorf("hafta sonu: %s %v", c, a)
	}
	cfg.WeekdaysOnly = true
	if c, a := askOffHoursCond(conceptBusiness, cfg); !strings.Contains(c, "toDayOfWeek(sql_timestamp, 0, ?) <= 5") || bindCount(c) != len(a) {
		t.Errorf("mesai içi: %s %v", c, a)
	}
	// Time zone resolution: the rule's timezone parameter; if none the display time zone; if invalid UTC.
	def := defaultOffHoursCfg("Europe/London")
	if def.TZ != "Europe/London" || defaultOffHoursCfg("Not/AZone").TZ != "UTC" || defaultOffHoursCfg("").TZ != "UTC" {
		t.Errorf("varsayılan saat dilimi: %+v", def)
	}
	got := offHoursFromParams(map[string]any{"start_hour": 9, "end_hour": 18, "weekdays_only": false, "timezone": "America/New_York"}, def)
	if got.Start != 9 || got.End != 18 || got.WeekdaysOnly || got.TZ != "America/New_York" || !got.FromRule {
		t.Errorf("kuraldan: %+v", got)
	}
	got = offHoursFromParams(map[string]any{"start_hour": 8, "end_hour": 19}, def)
	if got.TZ != "Europe/London" || !got.WeekdaysOnly {
		t.Errorf("zaman dilimsiz kural ekran dilimini kullanmalı: %+v", got)
	}
	if got = offHoursFromParams(map[string]any{"start_hour": 20, "end_hour": 8}, def); got.FromRule || got.Start != 8 {
		t.Errorf("geçersiz kural varsayılana düşmeli: %+v", got)
	}
	// The report parameter round trip; an invalid time zone / range is rejected.
	mode, c2, ok := decodeOffHours(cfg.encode(conceptOffHours))
	if !ok || mode != conceptOffHours || c2 != cfg {
		t.Errorf("gidiş-dönüş: %v %+v %v", mode, c2, ok)
	}
	for _, bad := range []string{"off_hours|8|19|1|Mars/Base", "off_hours|19|8|1|UTC", "x|8|19|1|UTC", "off_hours|8|19|1", "off_hours|8|19|1|UTC'; DROP TABLE x"} {
		if _, _, ok := decodeOffHours(bad); ok {
			t.Errorf("%q reddedilmeliydi", bad)
		}
	}
}

func TestConceptSQLBuildersAreParameterised(t *testing.T) {
	evil := []string{`x'; DROP TABLE users; --`, "a\\b", "ünï\x1fcode"}
	t.Run("sensitive", func(t *testing.T) {
		cond, args := askSensitiveCond(evil)
		if strings.Contains(cond, "DROP") || strings.Contains(cond, "ünï") || bindCount(cond) != 1 || len(args) != 1 {
			t.Fatalf("anahtarlar parametre olmalı: %s", cond)
		}
		if got, ok := args[0].([]string); !ok || !slices.Equal(got, evil) {
			t.Fatalf("arg: %v", args[0])
		}
		for _, want := range []string{"arrayExists(o -> has(?, concat(toString(db_name), char(31), o))", "splitByChar(',', toString(objects))", "public"} {
			if !strings.Contains(cond, want) {
				t.Errorf("%q yok: %s", want, cond)
			}
		}
		if c, a := askSensitiveCond(nil); c != "0" || a != nil {
			t.Errorf("üye yok → eşleşme yok: %s %v", c, a)
		}
	})
	t.Run("rows", func(t *testing.T) {
		cond, args, ok := askRowsCond(rowKindReturned, 100001)
		if !ok || strings.Contains(cond, "100001") || !strings.Contains(cond, "length(toString(returned_data_count)) >= 6") || !strings.Contains(cond, "toInt64OrZero(toString(returned_data_count)) >= ?") || !slices.Equal(args, []any{int64(100001)}) {
			t.Fatalf("returned: %s %v", cond, args)
		}
		cond, args, _ = askRowsCond(rowKindAny, 1001)
		if !strings.Contains(cond, "returned_data_count") || !strings.Contains(cond, "records_affected") || !strings.Contains(cond, " OR ") || len(args) != 2 {
			t.Fatalf("any: %s %v", cond, args)
		}
		if _, _, ok := askRowsCond("x'; --", 5); ok {
			t.Error("bilinmeyen tür reddedilmeli")
		}
		if _, _, ok := askRowsCond(rowKindAny, 0); ok {
			t.Error("eşik 0 reddedilmeli")
		}
		if k, n, ok := decodeRows("returned|100001"); !ok || k != rowKindReturned || n != 100001 {
			t.Errorf("decodeRows: %v %v %v", k, n, ok)
		}
		if _, _, ok := decodeRows("returned|-5"); ok {
			t.Error("negatif eşik reddedilmeli")
		}
	})
	t.Run("accounts", func(t *testing.T) {
		cond, args := askAccountsCond(conceptAcctNonService, []string{`SVC'; DROP`, "Svc_B"})
		got, _ := args[0].([]string)
		if cond != "lower(db_user) NOT IN ?" || !slices.Equal(got, []string{`svc'; drop`, "svc_b"}) || strings.Contains(cond, "DROP") {
			t.Fatalf("%s %v", cond, args)
		}
		if c, _ := askAccountsCond(conceptAcctService, []string{"a"}); c != "lower(db_user) IN ?" {
			t.Errorf("service: %s", c)
		}
		if c, _ := askAccountsCond(conceptAcctService, nil); c != "0" {
			t.Errorf("boş servis listesi hiçbir satırı eşlememeli: %s", c)
		}
	})
	t.Run("dormant", func(t *testing.T) {
		cond, args := askDormantCond([]string{"Ali", "X'Y"})
		if cond != "lower(db_user) IN ?" || !slices.Equal(args[0].([]string), []string{"ali", "x'y"}) {
			t.Fatalf("%s %v", cond, args)
		}
		if c, _ := askDormantCond(nil); c != "0" {
			t.Errorf("uykuda hesap yok → eşleşme yok: %s", c)
		}
	})
	t.Run("sequence", func(t *testing.T) {
		from := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
		to := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
		cond := askSequenceCond(from, to, 600)
		for _, want := range []string{"windowFunnel(600)(ts, f, o) >= 2", "GROUP BY client_ip", "toDateTime64('2026-11-22 00:00:00', 3)", "toDateTime64('2026-11-29 00:00:00', 3)",
			"request_type = 'SESSION_CONNECT'", "argMin(log_id, sql_timestamp)", "client_ip IN (SELECT client_ip FROM global_db_activity_logs"} {
			if !strings.Contains(cond, want) {
				t.Errorf("%q yok", want)
			}
		}
		if strings.Contains(cond, "?") {
			t.Error("sequence koşulu argümansızdır (pencere doğrulanmış zaman)")
		}
		if askSequenceCond(from.In(time.FixedZone("x", 3*3600)), to, 600) != cond {
			t.Error("pencere UTC'ye çevrilmeli")
		}
	})
}

// Report hook: the same condition as Q&A (the same builders), a corrupt value / unknown key is safe.
func TestConceptReportHook(t *testing.T) {
	gm := &GuardiumManager{}
	ctx := context.Background()
	from, to := "2026-11-22 00:00:00", "2026-11-29 00:00:00"
	cfg := askOffHoursCfg{Start: 8, End: 19, WeekdaysOnly: true, TZ: "Europe/Istanbul"}

	if _, _, handled, _ := gm.askConceptReportCond(ctx, "dbuser", "eq", "x", from, to); handled {
		t.Error("bizim olmayan anahtar işlenmemeli")
	}
	// qs_off_hours
	wantC, wantA := askOffHoursCond(conceptOffHours, cfg)
	c, a, handled, err := gm.askConceptReportCond(ctx, "qsoffhours", "eq", cfg.encode(conceptOffHours), from, to)
	if !handled || err != nil || c != wantC || len(a) != len(wantA) {
		t.Fatalf("offhours: %v %v %s", handled, err, c)
	}
	// qs_rows
	wantC, wantA, _ = askRowsCond(rowKindAny, 5000)
	c, a, handled, err = gm.askConceptReportCond(ctx, "qsrows", "eq", "any|5000", from, to)
	if !handled || err != nil || c != wantC || len(a) != len(wantA) {
		t.Fatalf("rows: %v %v %s %v", handled, err, c, a)
	}
	// qs_login_seq: pencere raporun from/to'sundan
	c, _, handled, err = gm.askConceptReportCond(ctx, "qsloginseq", "eq", "600", from, to)
	if !handled || err != nil || c != askSequenceCond(time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC), 600) {
		t.Fatalf("seq: %v %v", handled, err)
	}
	// qs_accounts: a clear error while the directory is not connected, the same condition as ask when connected.
	SetServiceAccountLister(nil)
	if _, _, handled, err = gm.askConceptReportCond(ctx, "qsaccounts", "eq", "non_service", from, to); !handled || err == nil || !strings.Contains(err.Error(), "directory") && !strings.Contains(err.Error(), "dizin") {
		t.Fatalf("dizinsiz: %v %v", handled, err)
	}
	SetServiceAccountLister(ServiceAccountFunc(func(context.Context) ([]string, error) { return []string{"svc_app"}, nil }))
	defer SetServiceAccountLister(nil)
	wantC, wantA = askAccountsCond(conceptAcctNonService, []string{"svc_app"})
	c, a, handled, err = gm.askConceptReportCond(ctx, "qsaccounts", "eq", "non_service", from, to)
	if !handled || err != nil || c != wantC || !slices.Equal(a[0].([]string), wantA[0].([]string)) {
		t.Fatalf("accounts: %v %v %s", handled, err, c)
	}
	// Corrupt values 400 (handled + error): no condition is produced.
	for _, bad := range []struct{ k, op, v string }{
		{"qsoffhours", "eq", "off_hours|8|19|1|Mars/Base"}, {"qsoffhours", "contains", cfg.encode(conceptOffHours)},
		{"qsrows", "eq", "any|abc"}, {"qsrows", "eq", "evil|5"}, {"qsaccounts", "eq", "x"}, {"qssensitive", "eq", "sens.all'; DROP"},
		{"qsloginseq", "eq", "0"}, {"qsloginseq", "eq", "999999"}, {"qsdormant", "eq", "x"},
	} {
		if c, _, handled, err := gm.askConceptReportCond(ctx, bad.k, bad.op, bad.v, from, to); !handled || err == nil || c != "" {
			t.Errorf("%v: reddedilmeliydi: %v %v %q", bad, handled, err, c)
		}
	}
	// If the window is invalid the sequence / dormant filter is not applied.
	if _, _, handled, err = gm.askConceptReportCond(ctx, "qsloginseq", "eq", "600", "x", to); !handled || err == nil {
		t.Error("geçersiz pencere reddedilmeli")
	}
}

// Q&A and the report produce the same condition (the report parameter's value comes from the filter's Value and is decoded back).
func TestConceptFilterValueRoundTripsToReportCond(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	from, to := now.AddDate(0, 0, -7), now
	gm := &GuardiumManager{}
	for _, q := range []string{
		"DDL outside business hours last 7 days", "DDL on weekends last 7 days", "GRANT during business hours last 7 days",
		"statements returning over 100,000 rows last 7 days", "Failed logins followed by a successful login from the same client last 7 days",
	} {
		raw, _ := parseAssistantPlan(`{"answer":"list"}`, q, now)
		cf, _, notes := resolveConcepts(raw, conceptStub(from, to))
		if len(cf) != 1 || len(notes) != 0 {
			t.Fatalf("%q: %+v %+v", q, cf, notes)
		}
		plan := askPlan{Filters: cf}
		rep := askReportFor(plan, nil, "", from, to)
		var key, val string
		for _, cp := range askConceptParams {
			for _, p := range rep.Params {
				if p.Key == cp.param {
					key, val = strings.ReplaceAll(cp.param, "_", ""), p.Value
				}
			}
		}
		op, operand := parseFilterValue(val)
		c, a, handled, err := gm.askConceptReportCond(context.Background(), key, op, operand, from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05"))
		if !handled || err != nil || c != cf[0].cond || len(a) != len(cf[0].args) {
			t.Errorf("%q: rapor koşulu soru-cevapla aynı olmalı: %v %v\n%s\n%s", q, handled, err, c, cf[0].cond)
		}
	}
}

func TestWhereTextShowsConceptsReadably(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	raw, _ := parseAssistantPlan(`{"answer":"list"}`, "Reads of sensitive tables outside business hours in the last 30 days", now)
	plan := resolvePlan(raw, askVocab{MinTime: now.AddDate(-1, 0, 0), MaxTime: now}, time.UTC)
	c := conceptStub(now.AddDate(0, 0, -30), now)
	c.SensKeys["sens.all"] = []string{"a\x1fb", "c\x1fd", "e\x1ff", "g\x1fh", "i\x1fj", "k\x1fl", "m\x1fn", "o\x1fp"}
	cf, _, _ := resolveConcepts(raw, c)
	plan.Filters = append(plan.Filters, cf...)
	w := askWhereText(plan, nil)
	for _, want := range []string{"toTimeZone(sql_timestamp, 'Europe/Istanbul')", "… (+3)", "a · b"} {
		if !strings.Contains(w, want) {
			t.Errorf("%q yok:\n%s", want, w)
		}
	}
	if strings.Contains(w, "\x1f") {
		t.Error("ayraç karakteri görünmemeli")
	}
}

// The model prompt fits the 4096-token local context (the character upper bound, conservative at ~3 characters/token) and the new fields are in the right place of the schema.
func TestPlanRequestBudgetWithConcepts(t *testing.T) {
	r := planRequest("Hassas tabloların mesai dışında okunması", time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC))
	n := len(r.System) + len(r.JSONSchema)
	for _, m := range r.Messages {
		n += len(m.Content)
	}
	if n > 9000 || r.MaxTokens != 300 {
		t.Fatalf("istem %d karakter, MaxTokens %d", n, r.MaxTokens)
	}
	s := string(r.JSONSchema)
	pos := func(k string) int { return strings.Index(s, `"`+k+`":`) }
	if !(pos("sql_contains") < pos("group_by") && pos("group_by") < pos("sensitive") && pos("sensitive") < pos("min_rows") && pos("sequence") < pos("from") && pos("to") < pos("time_of_day") && pos("time_of_day") < pos("failed_only")) {
		t.Fatalf("şema sırası: %s", s)
	}
}

// The golden question set (scripts/release/assistant-golden.lab.json, the source of the "60 question" consistency set): none contains a new concept;
// the concept fields stay empty, no field of the existing plan is affected by the concept guards (the meaning does not change).
func TestGoldenQuestionsHaveNoConcepts(t *testing.T) {
	b, err := os.ReadFile("../../../../scripts/release/assistant-golden.lab.json")
	if err != nil {
		t.Skip("altın küme yok: ", err)
	}
	var items []struct {
		Question string `json:"question"`
	}
	if err := json.Unmarshal(b, &items); err != nil || len(items) < 10 {
		t.Fatalf("altın küme okunamadı: %v (%d)", err, len(items))
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, it := range items {
		if d := detectConcepts(it.Question); d.TimeOfDay != "" || len(d.Sensitive) > 0 || d.MinRows != 0 || d.Accounts != "" || d.Dormant || d.Sequence != "" {
			t.Errorf("%q: kavram tetiklenmemeliydi: %+v", it.Question, d)
		}
		p, err := parseAssistantPlan(`{"answer":"list"}`, it.Question, now)
		if err != nil || p.hasConcepts() {
			t.Errorf("%q: %+v %v", it.Question, p, err)
		}
	}
}

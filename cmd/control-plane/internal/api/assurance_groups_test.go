// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

func TestGroupRuleMatching(t *testing.T) {
	pii := catalogRow{db: "crm", obj: "customers", level: "high", labels: []string{"PII"}, regulations: []string{"KVKK Md.12", "GDPR Art.30/32"}}
	pci := catalogRow{db: "pay", obj: "cards", level: "critical", labels: []string{"PCI", "FIN"}, regulations: []string{"PCI DSS 3"}}
	low := catalogRow{db: "crm", obj: "notes", level: "low", labels: []string{"PII"}}
	none := catalogRow{db: "crm", obj: "orders", level: "none"}
	cases := []struct {
		name string
		rule GroupRule
		row  catalogRow
		want bool
	}{
		{"etiket", GroupRule{Labels: []string{"pii"}}, pii, true},
		{"etiket yok", GroupRule{Labels: []string{"PHI"}}, pii, false},
		{"düzenleme öneki", GroupRule{Regulations: []string{"KVKK"}}, pii, true},
		{"düzenleme öneki büyük/küçük", GroupRule{Regulations: []string{"pci dss"}}, pci, true},
		{"düzenleme yok", GroupRule{Regulations: []string{"HIPAA"}}, pii, false},
		{"seviye", GroupRule{MinLevel: "high"}, pii, true},
		{"seviye altı", GroupRule{MinLevel: "high"}, low, false},
		{"hassas olmayan hiçbir gruba", GroupRule{ObjPattern: "*"}, none, false},
		{"desen", GroupRule{DBPattern: "CR*", ObjPattern: "cust?mers"}, pii, true},
		{"desen dışı", GroupRule{DBPattern: "pay*"}, pii, false},
		{"hepsi birlikte", GroupRule{Labels: []string{"PCI"}, Regulations: []string{"PCI"}, MinLevel: "critical", DBPattern: "pay"}, pci, true},
	}
	for _, c := range cases {
		if got := normGroupRule(c.rule).matches(c.row); got != c.want {
			t.Errorf("%s: %v, beklenen %v", c.name, got, c.want)
		}
	}
	if err := validateGroupRule(GroupRule{}); err == nil {
		t.Error("boş kural kabul edildi")
	}
	if err := validateGroupRule(GroupRule{MinLevel: "yüksek"}); err == nil {
		t.Error("geçersiz seviye kabul edildi")
	}
	if err := validateGroupRule(GroupRule{ObjPattern: "[a"}); err == nil {
		t.Error("geçersiz desen kabul edildi")
	}
	if ids := parseGroupIDs(map[string]any{"groups": []any{float64(7), "12", "x"}}); len(ids) != 2 || ids[0] != 7 || ids[1] != 12 {
		t.Fatalf("grup kimlikleri: %v", ids)
	}
	if sc := sensitiveScope(map[string]any{"groups": []any{float64(5), float64(9)}}); !strings.Contains(sc, "qs_group_objects FINAL WHERE active = 1 AND group_id IN (5,9)") {
		t.Fatalf("grup kapsamı: %s", sc)
	}
	if sc := sensitiveScope(map[string]any{"min_level": "critical"}); !strings.Contains(sc, "qs_sensitive_objects") {
		t.Fatalf("grup yokken seviye eşiği: %s", sc)
	}
	if err := validateRuleParams(AlertRule{Kind: "object_op", Params: map[string]any{"ops": []any{"UPDATE"}, "groups": []any{"abc"}}}); err == nil {
		t.Fatal("sayı olmayan grup kimliği kabul edildi")
	}
}

func groupByKey(t *testing.T, env alertEnv, key string) ObjectGroup {
	t.Helper()
	list, err := env.sens.ListGroups(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range list {
		if g.Key == key {
			return g
		}
	}
	t.Fatalf("%s grubu yok", key)
	return ObjectGroup{}
}

func memberSet(t *testing.T, env alertEnv, id int64) []string {
	t.Helper()
	ms, _, err := env.sens.GroupMembers(context.Background(), id, "", false, 1000, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, m := range ms {
		out = append(out, m.DB+"."+m.Obj)
	}
	sort.Strings(out)
	return out
}

// The ready-made groups fill automatically from the catalogue and are exactly consistent with the catalogue; a new member is marked "new" and written to the history; a catalogue member that
// no longer matches the rule is removed; manual members are managed in a static group; a ready-made group is protected; a group used by a rule cannot be deleted.
func TestSensitiveGroupsSyncFromCatalog(t *testing.T) {
	env := newAlertEnv(t, "sensitive-update")
	ctx := context.Background()
	env.catalogSeed(t) // Reclassify -> SyncGroups

	list, err := env.sens.ListGroups(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != len(builtinGroups()) {
		t.Fatalf("hazır grup sayısı %d, beklenen %d", len(list), len(builtinGroups()))
	}
	// Every ready-made group must equal the set computed independently from the catalogue with the same rule.
	cat, err := env.sens.loadCatalogRows(ctx, env.pg)
	if err != nil {
		t.Fatal(err)
	}
	nonEmpty := 0
	for _, b := range builtinGroups() {
		g := groupByKey(t, env, b.key)
		want := []string{}
		for _, c := range cat {
			if normGroupRule(b.rule).matches(c) {
				want = append(want, c.db+"."+c.obj)
			}
		}
		sort.Strings(want)
		got := memberSet(t, env, g.ID)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s üyeleri %v, katalog %v", b.key, got, want)
		}
		if len(got) > 0 {
			nonEmpty++
			if g.NewMembers != 0 {
				t.Fatalf("%s: ilk dolumdaki üyeler başlangıçtır, 'yeni' sayılmamalı: %d/%d", b.key, g.NewMembers, len(got))
			}
		}
		for _, m := range got {
			if m == "crm.orders" {
				t.Fatalf("hassas olmayan nesne gruba girdi: %s", b.key)
			}
		}
	}
	if nonEmpty < 3 {
		t.Fatalf("katalog tohumundan en az üç hazır grup dolmalı, dolan: %d", nonEmpty)
	}
	hist, err := env.sens.GroupHistory(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	added := 0
	for _, h := range hist {
		if h.Action == "added" && h.Actor == "system" {
			added++
		}
	}
	var members int
	if err := env.pg.QueryRow(`SELECT count(*) FROM qs_group_objects`).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if added != members {
		t.Fatalf("her katalog üyeliği geçmişte 'added' olmalı: %d / %d", added, members)
	}
	// The second sync changes nothing (added/removed 0).
	if res, err := env.sens.SyncGroups(ctx); err != nil || res.Added != 0 || res.Removed != 0 {
		t.Fatalf("tekrar senkron: %+v %v", res, err)
	}

	// A sensitive object that appears in the catalogue after the first fill enters the groups IMMEDIATELY and is marked "new".
	if err := env.sens.SetManual(ctx, "crm", "kimlik_arsivi", "critical", []string{"PII"}, "test", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"sens.all", "sens.high", "sens.critical", "class.pii"} {
		g := groupByKey(t, env, key)
		ms, _, _ := env.sens.GroupMembers(ctx, g.ID, "kimlik_arsivi", false, 10, 0)
		if len(ms) != 1 || !ms[0].IsNew || ms[0].Source != "catalog" || g.NewMembers != 1 {
			t.Fatalf("%s: yeni nesne hemen ve 'yeni' olarak girmeli: %+v (yeni %d)", key, ms, g.NewMembers)
		}
	}
	if g := groupByKey(t, env, "class.phi"); g.NewMembers != 0 {
		t.Fatalf("PII nesnesi PHI grubuna girmemeli")
	}
	list, _ = env.sens.ListGroups(ctx, nil)
	if list[0].Key != "sens.all" || list[3].Key != "class.pii" || list[8].Key != "reg.kvkk" {
		t.Fatalf("hazır grupların sırası: %s %s %s", list[0].Key, list[3].Key, list[8].Key)
	}

	// Own dynamic group: name pattern; when the rule changes the member leaves and "removed" is written to the history.
	dyn, err := env.sens.CreateGroup(ctx, GroupInput{Name: ptr("Maaş ve ödeme"), Kind: GroupDynamic, Rule: &GroupRule{ObjPattern: "sal*"}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if got := memberSet(t, env, dyn.ID); strings.Join(got, ",") != "crm.salary" {
		t.Fatalf("dinamik grup: %v", got)
	}
	if _, err := env.sens.UpdateGroup(ctx, dyn.ID, GroupInput{Rule: &GroupRule{ObjPattern: "pay*"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := memberSet(t, env, dyn.ID); strings.Join(got, ",") != "crm.payments" {
		t.Fatalf("kural değişikliği sonrası: %v", got)
	}
	h, _ := env.sens.GroupHistory(ctx, dyn.ID, 100)
	acts := []string{}
	for _, x := range h {
		acts = append(acts, x.Action+":"+x.Obj)
	}
	if !strings.Contains(strings.Join(acts, " "), "removed:salary") || !strings.Contains(strings.Join(acts, " "), "added:payments") {
		t.Fatalf("geçmiş: %v", acts)
	}
	if _, err := env.sens.AddGroupMembers(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "x"}}, "admin"); err == nil {
		t.Fatal("dinamik gruba elle üye eklenebildi")
	}

	// Static group: add/remove manually; the catalogue information is copied; a manually added one is not "new".
	st, err := env.sens.CreateGroup(ctx, GroupInput{Name: ptr("Maaş tabloları"), Kind: GroupStatic}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := env.sens.AddGroupMembers(ctx, st.ID, []GroupObjectRef{{DB: "crm", Obj: "salary"}, {DB: "crm", Obj: "salary"}}, "admin"); err != nil || n != 1 {
		t.Fatalf("elle ekleme: %d %v", n, err)
	}
	ms, _, _ := env.sens.GroupMembers(ctx, st.ID, "", false, 10, 0)
	if len(ms) != 1 || ms[0].Source != "manual" || ms[0].IsNew || ms[0].Level == "" {
		t.Fatalf("elle üye: %+v", ms)
	}
	if _, err := env.sens.CreateGroup(ctx, GroupInput{Name: ptr("maaş TABLOLARI"), Kind: GroupStatic}, "admin"); err == nil {
		t.Fatal("aynı adla ikinci grup açılabildi")
	}

	// Review: the new ones are reset.
	pii := groupByKey(t, env, "class.pii")
	if pii.NewMembers > 0 {
		if n, err := env.sens.ReviewGroupMembers(ctx, pii.ID, nil, "denetci"); err != nil || int64(n) != pii.NewMembers {
			t.Fatalf("gözden geçirme: %d %v", n, err)
		}
		if g := groupByKey(t, env, "class.pii"); g.NewMembers != 0 {
			t.Fatalf("gözden geçirme sonrası yeni: %d", g.NewMembers)
		}
	}

	// A ready-made group is protected; a group used by a rule cannot be deleted.
	if _, err := env.sens.UpdateGroup(ctx, pii.ID, GroupInput{Name: ptr("x")}, "admin"); err != errGroupBuiltin {
		t.Fatalf("hazır grup değiştirilebildi: %v", err)
	}
	if err := env.sens.DeleteGroup(ctx, pii.ID, nil, "admin"); err != errGroupBuiltin {
		t.Fatalf("hazır grup silinebildi: %v", err)
	}
	if err := env.sens.DeleteGroup(ctx, st.ID, []string{"Hassas tabloda UPDATE"}, "admin"); err == nil {
		t.Fatal("kuralın kullandığı grup silinebildi")
	}
	if err := env.sens.DeleteGroup(ctx, st.ID, nil, "admin"); err != nil {
		t.Fatal(err)
	}
}

func ptr[T any](v T) *T { return &v }

// Alarm rule tied to a group: only an operation on a member of the group produces an alarm (even a sensitive table outside the group does not); the group name is in the alarm fields
// and evidence; a row returning from the archive (restore) does not produce an alarm; the group scope appears in the fields sent to syslog.
func TestAlertRuleScopedByGroup(t *testing.T) {
	env := newAlertEnv(t, "sensitive-update")
	ctx := context.Background()
	env.catalogSeed(t)
	st, err := env.sens.CreateGroup(ctx, GroupInput{Name: ptr("Maaş tabloları"), Kind: GroupStatic}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.AddGroupMembers(ctx, st.ID, []GroupObjectRef{{DB: "crm", Obj: "salary"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.eng.SaveRule(ctx, "sensitive-update", RuleInput{ChannelIDs: []string{env.chID}, Params: map[string]any{"ops": []any{"UPDATE"}, "groups": []any{float64(st.ID)}, "max_event_age_hours": 72}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := env.eng.RunOnce(ctx); err != nil { // cursor
		t.Fatal(err)
	}
	restored := liveEvent("veli", "UPDATE", "salary", "UPDATE salary SET amount = 2")
	restored.source = "restore:col1"
	insertEvents(t, env.conn, []testEvent{
		liveEvent("veli", "UPDATE", "salary", "UPDATE salary SET amount = 0"),
		liveEvent("veli", "UPDATE", "customers", "UPDATE customers SET name = 'x'"), // sensitive but not in the group
		restored,
	})
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got := env.alertsBy(t, "sensitive-update")
	if len(got) != 1 || got[0].Fingerprint != "object_op|crm|salary|UPDATE" {
		t.Fatalf("yalnız grup üyesine alarm beklenirdi: %+v", got)
	}
	if got[0].EventCount != 1 {
		t.Fatalf("arşivden dönen satır sayılmamalı: %d", got[0].EventCount)
	}
	b, _ := json.Marshal(got[0].Evidence["groups"])
	if !strings.Contains(string(b), "Maaş tabloları") {
		t.Fatalf("kanıtta grup adı yok: %s", b)
	}
	if sc, _ := json.Marshal(got[0].Evidence["scope_groups"]); string(sc) != `["Maaş tabloları"]` {
		t.Fatalf("kapsam grubu yalnız kuralın grubu olmalı: %s", sc)
	}
	// All groups in definition order: ready-made level groups before the user group.
	var all []string
	_ = json.Unmarshal(b, &all)
	if len(all) < 2 || all[len(all)-1] != "Maaş tabloları" {
		t.Fatalf("grup sırası: %v", all)
	}
	// When the group scope is removed (level threshold) customers also produces an alarm: counter-evidence that the group scope really narrows.
	if _, err := env.eng.SaveRule(ctx, "sensitive-update", RuleInput{Params: map[string]any{"ops": []any{"UPDATE"}, "min_level": "high", "max_event_age_hours": 72}}, "admin"); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, env.conn, []testEvent{liveEvent("veli", "UPDATE", "customers", "UPDATE customers SET name = 'y'")})
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fps := []string{}
	for _, a := range env.alertsBy(t, "sensitive-update") {
		fps = append(fps, a.Fingerprint)
	}
	if !strings.Contains(strings.Join(fps, " "), "object_op|crm|customers|UPDATE") {
		t.Fatalf("seviye eşiğiyle customers alarmı beklenirdi: %v", fps)
	}

	// HTTP: the list shows that the rule uses the group; a group in use cannot be deleted (400); an analyst can read but not write.
	h := newHTTPHarness(t, env.eng.assurance)
	if _, err := env.eng.SaveRule(ctx, "sensitive-update", RuleInput{Params: map[string]any{"ops": []any{"UPDATE"}, "groups": []any{float64(st.ID)}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	code, body := h.do(auth.RoleAnalyst, "ali", "GET", "/api/v1/assurance/groups", nil)
	if code != 200 || !strings.Contains(fmt.Sprint(body["groups"]), "Maaş tabloları") || !strings.Contains(fmt.Sprint(body["groups"]), "used_by:[") {
		t.Fatalf("liste: %d %v", code, body)
	}
	if code, b := h.do(auth.RoleAdmin, "root", "DELETE", fmt.Sprintf("/api/v1/assurance/groups/%d", st.ID), nil); code != 400 || !strings.Contains(fmt.Sprint(b), "alarm kurallarında") {
		t.Fatalf("kullanılan grup silinebildi: %d %v", code, b)
	}
	if code, _ := h.do(auth.RoleAnalyst, "ali", "POST", "/api/v1/assurance/groups", map[string]any{"name": "x", "kind": "static"}); code != 403 {
		t.Fatalf("analist grup açabildi: %d", code)
	}
	if code, b := h.do(auth.RoleAdmin, "root", "POST", "/api/v1/assurance/groups", map[string]any{"name": "KVKK özel", "kind": "dynamic", "rule": map[string]any{"regulations": []string{"KVKK Md.6"}}}); code != 200 || b["kind"] != "dynamic" {
		t.Fatalf("dinamik grup oluşturma: %d %v", code, b)
	}
	if code, b := h.do(auth.RoleAdmin, "root", "GET", fmt.Sprintf("/api/v1/assurance/groups/%d", st.ID), nil); code != 200 || fmt.Sprint(b["total"]) != "1" {
		t.Fatalf("ayrıntı: %d %v", code, b)
	}
	if code, b := h.do(auth.RoleAuditor, "denetci", "GET", "/api/v1/assurance/groups/history", nil); code != 200 || !strings.Contains(fmt.Sprint(b["history"]), "Maaş tabloları") {
		t.Fatalf("geçmiş: %d %v", code, b)
	}
	// Paged history: total, page size, next page with offset, action and search filter, time range.
	hAll, hTotal, hErr := env.sens.GroupHistoryPage(context.Background(), GroupHistoryQuery{Limit: 1000})
	if hErr != nil || hTotal != len(hAll) || hTotal < 3 {
		t.Fatalf("sayfalı geçmiş: %v %d %d", hErr, hTotal, len(hAll))
	}
	p1, t1, _ := env.sens.GroupHistoryPage(context.Background(), GroupHistoryQuery{Limit: 2})
	p2, _, _ := env.sens.GroupHistoryPage(context.Background(), GroupHistoryQuery{Limit: 2, Offset: 2})
	if t1 != hTotal || len(p1) != 2 || len(p2) == 0 || p1[0].ID != hAll[0].ID || p2[0].ID != hAll[2].ID {
		t.Fatalf("sayfa: %d %d %d", t1, len(p1), len(p2))
	}
	cr, tc, _ := env.sens.GroupHistoryPage(context.Background(), GroupHistoryQuery{Limit: 1000, Action: "created", Q: "maaş"})
	if tc == 0 || tc != len(cr) {
		t.Fatalf("işlem+arama süzgeci: %d %d", tc, len(cr))
	}
	for _, x := range cr {
		if x.Action != "created" || !strings.Contains(strings.ToLower(x.GroupName+x.Obj+x.Actor), "maaş") {
			t.Fatalf("süzgece uymayan satır: %+v", x)
		}
	}
	if _, tf, _ := env.sens.GroupHistoryPage(context.Background(), GroupHistoryQuery{Limit: 10, From: time.Now().Add(time.Hour)}); tf != 0 {
		t.Fatalf("gelecekten başlayan aralık boş olmalı: %d", tf)
	}
	if code, b := h.do(auth.RoleAuditor, "denetci", "GET", "/api/v1/assurance/groups/history?limit=1&offset=1&action=created", nil); code != 200 || fmt.Sprint(b["total"]) == "0" || len(b["history"].([]any)) != 1 {
		t.Fatalf("geçmiş sayfası (HTTP): %d %v", code, b)
	}
}

// The report filter "group:<sensitive data group>" in the object column: matches if one of the row's objects (in the same database) is a member of the group;
// "!group:" gives the opposite; a table of the same name in another database does not match; a row returning from the archive is also reported (even if it would not produce an alarm).
func TestReportFilterBySensitiveGroup(t *testing.T) {
	env := newAlertEnv(t, "sensitive-update")
	ctx := context.Background()
	env.catalogSeed(t)
	st, err := env.sens.CreateGroup(ctx, GroupInput{Name: ptr("Rapor maaş"), Kind: GroupStatic}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.AddGroupMembers(ctx, st.ID, []GroupObjectRef{{DB: "crm", Obj: "salary"}, {DB: "appdb", Obj: "customers"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	env.gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: env.pg}, "")
	if err := env.gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	restored := testEvent{tsAgo: 20 * time.Minute, user: "arsiv", verb: "SELECT", objects: "salary", sql: "SELECT * FROM salary", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1", source: "restore:col1"}
	insertEvents(t, env.conn, []testEvent{
		{tsAgo: 30 * time.Minute, user: "u1", verb: "UPDATE", objects: "salary", sql: "UPDATE salary SET a=1", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"},
		{tsAgo: 29 * time.Minute, user: "u2", verb: "SELECT", objects: "orders, salary", sql: "SELECT * FROM orders JOIN salary", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"},
		{tsAgo: 28 * time.Minute, user: "u3", verb: "SELECT", objects: "customers", sql: "SELECT * FROM customers", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"},
		{tsAgo: 27 * time.Minute, user: "u4", verb: "SELECT", objects: "salary", sql: "SELECT * FROM salary", db: "hr", serverType: "MSSQL", serverIP: "10.0.0.1"},
		// 2.0.111 F6: a PostgreSQL pgaudit DDL names the table "public.customers"; the member key is "customers". On MSSQL a
		// "public." prefix is not stripped.
		{tsAgo: 26 * time.Minute, user: "pgddl", verb: "ALTER", objects: "public.customers", sql: "ALTER TABLE public.customers ADD c int", db: "appdb", serverType: "POSTGRESQL", serverIP: "10.0.0.9"},
		{tsAgo: 25 * time.Minute, user: "msq", verb: "SELECT", objects: "public.salary", sql: "SELECT * FROM public.salary", db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1"},
		restored,
	})
	run := func(filter string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"target_ip": "qubesight:all", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
			"from_date": now.Add(-2 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
			"fetch_size": 100, "index_from": 1, "parameters": map[string]any{"objects": filter}})
		w := httptest.NewRecorder()
		env.gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
		var out struct {
			Data  []map[string]any `json:"data"`
			Error string           `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Error != "" {
			t.Fatalf("%s: %v %s", filter, err, w.Body.String())
		}
		users := []string{}
		for _, r := range out.Data {
			for k, v := range r {
				// "seed": the event of the catalogue seed (at the window boundary, two hours ago); kept out of the filter test.
				if (strings.EqualFold(k, "DB User Name") || strings.EqualFold(k, "db_user")) && !strings.EqualFold(fmt.Sprint(v), "seed") {
					users = append(users, fmt.Sprint(v))
				}
			}
		}
		sort.Strings(users)
		return strings.Join(users, ",")
	}
	if got := run("group:Rapor maaş"); strings.ToLower(got) != "arsiv,pgddl,u1,u2" {
		t.Fatalf("grupta: %q (hr.salary ve customers olmamalı; arşiv satırı raporlanmalı)", got)
	}
	got := run("!group:Rapor maaş")
	if strings.Contains(strings.ToLower(got), "u1") || !strings.Contains(strings.ToLower(got), "u3") || !strings.Contains(strings.ToLower(got), "u4") {
		t.Fatalf("grupta değil: %q", got)
	}
}

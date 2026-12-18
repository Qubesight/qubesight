// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

func pinMember(t *testing.T, env alertEnv, id int64, obj string) (GroupMember, bool) {
	t.Helper()
	ms, _, err := env.sens.GroupMembersQ(context.Background(), id, GroupMemberQuery{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.DB+"."+m.Obj == obj {
			return m, true
		}
	}
	return GroupMember{}, false
}

func chActiveMembers(t *testing.T, env alertEnv, id int64) string {
	t.Helper()
	rows, err := env.conn.Query(context.Background(), `SELECT db_name, obj FROM qs_group_objects FINAL WHERE active = 1 AND group_id = ? ORDER BY db_name, obj`, uint64(id))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d, o string
		if err := rows.Scan(&d, &o); err != nil {
			t.Fatal(err)
		}
		out = append(out, d+"."+o)
	}
	return strings.Join(out, ",")
}

// Add manually to a dynamic group (pin): the pinned member stays in the group after sync and rule change; every reader (group screen, alarm
// "Group" field, report filter, ClickHouse alarm scope) sees it; when the pin is removed the rule decides; it cannot coexist with
// false positive and asks for explicit confirmation in both directions; it works in a ready-made group too; it is rejected in a static group; the HTTP endpoints need the administrator and are audited.
func TestGroupPinnedMembersSurviveSyncAndRuleChange(t *testing.T) {
	env := newAlertEnv(t, "sensitive-update")
	ctx := context.Background()
	env.catalogSeed(t)

	dyn, err := env.sens.CreateGroup(ctx, GroupInput{Name: ptr("Sabit test"), Kind: GroupDynamic, Rule: &GroupRule{ObjPattern: "sal*"}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(memberSet(t, env, dyn.ID), ","); got != "crm.salary" {
		t.Fatalf("başlangıç: %s", got)
	}
	// crm.salary comes from the rule (pinned), crm.orders is not sensitive (never matches the rule), crm.qs_pin_yok is not in the catalogue.
	res, err := env.sens.PinGroupMembers(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "salary"}, {DB: "crm", Obj: "orders"}, {DB: "crm", Obj: "qs_pin_yok"}, {DB: "crm", Obj: "orders"}}, false, "admin")
	if err != nil || res.Count != 3 || res.Already != 0 {
		t.Fatalf("sabitleme: %+v %v", res, err)
	}
	if res2, err := env.sens.PinGroupMembers(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "orders"}}, false, "admin"); err != nil || res2.Count != 0 || res2.Already != 1 {
		t.Fatalf("ikinci sabitleme: %+v %v", res2, err)
	}
	m, ok := pinMember(t, env, dyn.ID, "crm.salary")
	if !ok || !m.Pinned || m.Source != groupSourceManual || m.AddedBy != "admin" || m.RuleMatch == nil || !*m.RuleMatch || m.Level == "" {
		t.Fatalf("kuraldan gelen üye sabitlendi: %+v", m)
	}
	if m, _ := pinMember(t, env, dyn.ID, "crm.orders"); !m.Pinned || m.RuleMatch == nil || *m.RuleMatch {
		t.Fatalf("kurala uymayan sabit üye: %+v", m)
	}
	if g, _ := env.sens.GetGroup(ctx, dyn.ID); g.Pinned != 3 || g.Members != 3 {
		t.Fatalf("grup sayaçları: %+v", g)
	}
	if ms, total, _ := env.sens.GroupMembersQ(ctx, dyn.ID, GroupMemberQuery{OnlyPinned: true}); total != 3 || len(ms) != 3 {
		t.Fatalf("yalnız sabitler süzgeci: %d", total)
	}

	// Sync (reclassification) and rule change do not touch pinned members.
	if _, err := env.sens.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.SyncGroups(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.UpdateGroup(ctx, dyn.ID, GroupInput{Rule: &GroupRule{ObjPattern: "pay*"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(memberSet(t, env, dyn.ID), ","); got != "crm.orders,crm.payments,crm.qs_pin_yok,crm.salary" {
		t.Fatalf("kural değişikliği sonrası sabitler kalmalı, payments eklenmeli: %s", got)
	}
	if m, _ := pinMember(t, env, dyn.ID, "crm.salary"); !m.Pinned || m.RuleMatch == nil || *m.RuleMatch {
		t.Fatalf("salary artık kurala uymuyor ama sabit: %+v", m)
	}

	// Every reader sees the pinned member: the alarm/syslog group field, the report filter, the ClickHouse alarm scope.
	if names := strings.Join(env.sens.GroupNamesForObject(ctx, "crm", "orders"), "|"); !strings.Contains(names, "Sabit test") {
		t.Fatalf("GroupsForObject sabit üyeyi görmüyor: %s", names)
	}
	keys, isSens, err := env.gm.sensitiveGroupKeys(ctx, "Sabit test")
	if err != nil || !isSens || !strings.Contains(strings.Join(keys, ","), "crm\x1forders") {
		t.Fatalf("rapor süzgeci sabit üyeyi görmüyor: %v %v %v", keys, isSens, err)
	}
	if got := chActiveMembers(t, env, dyn.ID); got != "crm.orders,crm.payments,crm.qs_pin_yok,crm.salary" {
		t.Fatalf("ClickHouse yansısı: %s", got)
	}

	// When the pin is removed the rule decides: pinning and removing payments it stays (matches the rule), salary leaves (does not match).
	if _, err := env.sens.PinGroupMembers(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "payments"}}, false, "admin"); err != nil {
		t.Fatal(err)
	}
	un, err := env.sens.UnpinGroupMembers(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "payments"}, {DB: "crm", Obj: "salary"}, {DB: "crm", Obj: "customers"}}, "admin")
	if err != nil || un.Count != 2 || un.KeptByRule != 1 || un.Removed != 1 {
		t.Fatalf("sabitleme kaldırma: %+v %v", un, err)
	}
	if m, ok := pinMember(t, env, dyn.ID, "crm.payments"); !ok || m.Pinned || m.Source != groupSourceCatalog {
		t.Fatalf("kurala uyan üye katalog üyesi olarak kalmalı: %+v", m)
	}
	if _, err := env.sens.SyncGroups(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(memberSet(t, env, dyn.ID), ","); got != "crm.orders,crm.payments,crm.qs_pin_yok" {
		t.Fatalf("kaldırma + senkron sonrası: %s", got)
	}
	if got := chActiveMembers(t, env, dyn.ID); got != "crm.orders,crm.payments,crm.qs_pin_yok" {
		t.Fatalf("ClickHouse yansısı (kaldırma sonrası): %s", got)
	}

	// False positive <-> pin: marking a pinned member asks for confirmation and removes the pin.
	_, err = env.sens.MarkGroupFalsePositives(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "orders"}}, "test", false, "admin")
	var ce *groupConflictErr
	if !errors.As(err, &ce) || ce.code != "pinned_conflict" || strings.Join(ce.objects, ",") != "crm.orders" {
		t.Fatalf("sabit üyede onaysız yanlış pozitif: %v", err)
	}
	if _, ok := pinMember(t, env, dyn.ID, "crm.orders"); !ok {
		t.Fatal("reddedilen işaretleme üyeyi çıkarmamalı")
	}
	if n, err := env.sens.MarkGroupFalsePositives(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "orders"}, {DB: "crm", Obj: "payments"}}, "test", true, "admin"); err != nil || n != 2 {
		t.Fatalf("onaylı yanlış pozitif: %d %v", n, err)
	}
	// Pinning a false positive object also asks for confirmation and removes the mark.
	_, err = env.sens.PinGroupMembers(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "payments"}, {DB: "crm", Obj: "salary"}}, false, "admin")
	if !errors.As(err, &ce) || ce.code != "false_positive_conflict" || strings.Join(ce.objects, ",") != "crm.payments" {
		t.Fatalf("yanlış pozitifi onaysız sabitleme: %v", err)
	}
	if _, ok := pinMember(t, env, dyn.ID, "crm.salary"); ok {
		t.Fatal("reddedilen sabitleme hiçbir şey yazmamalı")
	}
	res, err = env.sens.PinGroupMembers(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "payments"}}, true, "admin")
	if err != nil || res.Count != 1 || strings.Join(res.FPCleared, ",") != "crm.payments" {
		t.Fatalf("onaylı sabitleme: %+v %v", res, err)
	}
	fps, _, _ := env.sens.GroupFalsePositives(ctx, dyn.ID, "", 100, 0)
	if len(fps) != 1 || fps[0].Obj != "orders" {
		t.Fatalf("yanlış pozitif listesi: %+v", fps)
	}
	// When a false positive is undone in a dynamic group it is not pinned again: orders, which does not match the rule, does not return to the group.
	if _, err := env.sens.RestoreGroupFalsePositives(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "orders"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, ok := pinMember(t, env, dyn.ID, "crm.orders"); ok {
		t.Fatal("geri alınan yanlış pozitif yeniden sabitlenmemeli")
	}
	hist, _ := env.sens.GroupHistory(ctx, dyn.ID, 200)
	acts := []string{}
	for _, h := range hist {
		acts = append(acts, h.Action+":"+h.Obj)
	}
	j := strings.Join(acts, " ")
	for _, want := range []string{"pinned:salary", "pinned:orders", "unpinned:salary", "unpinned:payments", "false_positive:orders", "fp_restored:orders"} {
		if !strings.Contains(j, want) {
			t.Fatalf("geçmişte %s yok: %s", want, j)
		}
	}

	// Ready-made group: a pinned non-sensitive object stays after reclassification; when the pin is removed it leaves (does not match the rule).
	pii := groupByKey(t, env, "class.pii")
	if _, err := env.sens.PinGroupMembers(ctx, pii.ID, []GroupObjectRef{{DB: "crm", Obj: "orders"}}, false, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}
	if m, ok := pinMember(t, env, pii.ID, "crm.orders"); !ok || !m.Pinned {
		t.Fatalf("hazır grupta sabit üye senkrondan sonra yok: %+v", m)
	}
	if un, err := env.sens.UnpinGroupMembers(ctx, pii.ID, []GroupObjectRef{{DB: "crm", Obj: "orders"}}, "admin"); err != nil || un.Removed != 1 {
		t.Fatalf("hazır grupta kaldırma: %+v %v", un, err)
	}

	// No pinning in a static group (the members are already manual).
	st, err := env.sens.CreateGroup(ctx, GroupInput{Name: ptr("Sabit statik"), Kind: GroupStatic}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.sens.PinGroupMembers(ctx, st.ID, []GroupObjectRef{{DB: "crm", Obj: "orders"}}, false, "admin"); !errors.Is(err, errGroupNotDyn) {
		t.Fatalf("statik grupta sabitleme: %v", err)
	}

	// HTTP: an analyst cannot pin; a conflict is 409 + code + list; a confirmed request passes; an audit record is written.
	h := newHTTPHarness(t, env.eng.assurance)
	path := fmt.Sprintf("/api/v1/assurance/groups/%d/pins", dyn.ID)
	if code, _ := h.do(auth.RoleAnalyst, "ali", "POST", path, map[string]any{"members": []map[string]string{{"db_name": "crm", "object": "salary"}}}); code != 403 {
		t.Fatalf("analist sabitleyebildi: %d", code)
	}
	if _, err := env.sens.MarkGroupFalsePositives(ctx, dyn.ID, []GroupObjectRef{{DB: "crm", Obj: "qs_pin_yok"}}, "x", true, "admin"); err != nil {
		t.Fatal(err)
	}
	code, b := h.do(auth.RoleAdmin, "root", "POST", path, map[string]any{"members": []map[string]string{{"db_name": "crm", "object": "qs_pin_yok"}}})
	if code != 409 || b["code"] != "false_positive_conflict" || fmt.Sprint(b["conflicts"]) != "[crm.qs_pin_yok]" || b["error_en"] == nil {
		t.Fatalf("HTTP çakışma: %d %v", code, b)
	}
	code, b = h.do(auth.RoleAdmin, "root", "POST", path, map[string]any{"members": []map[string]string{{"db_name": "crm", "object": "qs_pin_yok"}}, "clear_false_positives": true})
	if code != 200 || fmt.Sprint(b["count"]) != "1" {
		t.Fatalf("HTTP onaylı sabitleme: %d %v", code, b)
	}
	code, b = h.do(auth.RoleAdmin, "root", "POST", fmt.Sprintf("/api/v1/assurance/groups/%d/false-positives", dyn.ID), map[string]any{"members": []map[string]string{{"db_name": "crm", "object": "qs_pin_yok"}}})
	if code != 409 || b["code"] != "pinned_conflict" {
		t.Fatalf("HTTP sabit üyede yanlış pozitif: %d %v", code, b)
	}
	code, b = h.do(auth.RoleAdmin, "root", "DELETE", path, map[string]any{"members": []map[string]string{{"db_name": "crm", "object": "qs_pin_yok"}}})
	if code != 200 || fmt.Sprint(b["removed"]) != "1" {
		t.Fatalf("HTTP sabitleme kaldırma: %d %v", code, b)
	}
	code, b = h.do(auth.RoleAdmin, "root", "GET", fmt.Sprintf("/api/v1/assurance/groups/%d?pinned=1", dyn.ID), nil)
	if code != 200 || fmt.Sprint(b["total"]) != "1" || !strings.Contains(fmt.Sprint(b["members"]), "pinned:true") {
		t.Fatalf("HTTP yalnız sabitler: %d %v", code, b)
	}
	_ = env.audit.Flush(ctx)
	var audits int
	if err := env.pg.QueryRow(`SELECT count(*) FROM audit_events WHERE action IN ('sensitive_group_member_pinned','sensitive_group_member_unpinned')`).Scan(&audits); err != nil || audits < 3 {
		t.Fatalf("denetim kayıtları: %d %v", audits, err)
	}
}

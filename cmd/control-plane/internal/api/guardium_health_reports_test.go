// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Report responses (abridged) taken from a real Guardium 12.2 lab.
const (
	fixtureManagedUnits = `[
	 {"Host Name":"collector5.corp.example","Installed Policy":"- Log full details","Last Patch":"4018","Last Ping":"2026-10-18 23:14:30","Model":"","Online":"1","Port":"8443","Status":"online","Unit IP":"192.0.2.8","Unit Type":"Managed, Collector","Version":"12.2.3.0_r124233_main_1-el98-20260623_2259"},
	 {"Host Name":"alex-ltr.yourcompany.com","Installed Policy":"Default","Last Patch":"4018","Last Ping":"2026-10-18 23:14:30","Model":"","Online":"1","Port":"8443","Status":"online","Unit IP":"192.0.2.9","Unit Type":"Managed, App-Node","Version":"12.2.3.0_r124233_main_1-el98-20260623_2259"}]`
	fixtureStapStatus = `[
	 {"S-TAP Host":"192.0.2.128","Status":"Active","Last Response Received":"2026-10-18 23:19:29","S-TAP Version":"STAP-12.2.0.0_r121306_v12_2_1-20250916_1758","KTAP":"Yes","TEE":"No","DB Server Type":"mongodb","Instance Name":"","DB Port Min":"27017","Primary Host Name":"192.0.2.8","Encrypted?":"Unencrypted"},
	 {"S-TAP Host":"192.0.2.128","Status":"Active","Last Response Received":"2026-10-18 23:19:29","S-TAP Version":"STAP-12.2.0.0_r121306_v12_2_1-20250916_1758","KTAP":"Yes","TEE":"No","DB Server Type":"pgsql","Instance Name":"","DB Port Min":"5432","Primary Host Name":"192.0.2.8","Encrypted?":"Unencrypted"},
	 {"S-TAP Host":"couchbase:3:dbowner.corp.example:0:UC1","Status":"Inactive","Last Response Received":"2026-10-03 02:54:20","S-TAP Version":"Guardium_Universal Connector_(V1.2.44)","KTAP":"No","TEE":"No","DB Server Type":"COUCHBASE","Instance Name":"","Primary Host Name":"192.0.2.8"}]`
	fixtureStapPlaceholder = `[{"S-TAP Host":"","Status":"","Last Response Received":"2026-10-18 23:19:25","Instance Name":"Not an STAP UNIT"}]`
	fixtureGIMStatus       = `[
	 {"GIM Client Name":"dbowner.corp.example","GIM Client OS":"Linux","GIM Client OS Vendor":"rhel","GIM Module Name":"GIM","GIM Module State":"INSTALLED","GIM Module Version":"12.2.2.0_r123489_1","GIM Module Reports To":"N/A","GIM Module Scheduled":"No","GIM Client Install Date (UTC)":"2026-08-20 23:39:05"},
	 {"GIM Client Name":"dbowner.corp.example","GIM Client OS":"Linux","GIM Client OS Vendor":"rhel","GIM Module Name":"STAP","GIM Module State":"INSTALLED","GIM Module Version":"12.2.0.0_r121306_1","GIM Module Reports To":"192.0.2.8","GIM Module Scheduled":"No","GIM Client Install Date (UTC)":"2026-08-20 23:39:05"},
	 {"GIM Client Name":"dbowner.corp.example","GIM Client OS":"Linux","GIM Client OS Vendor":"rhel","GIM Module Name":"KTAP","GIM Module State":"INSTALLED","GIM Module Version":"12.2.0.0_r121306_9","GIM Module Reports To":"N/A","GIM Module Scheduled":"No","GIM Client Install Date (UTC)":"2026-08-20 23:39:05"}]`
	fixtureGIMModules = `[
	 {"Client IP":"192.0.2.128","Client Name":"dbowner.corp.example","Client OS":"Linux","Module Name":"STAP","Module Current Version":"12.2.0.0_r121306_1","Module Latest Available Version":"12.2.2.0_r123489_1","Module Set with Latest Version":"No"},
	 {"Client IP":"192.0.2.128","Client Name":"dbowner.corp.example","Client OS":"Linux","Module Name":"GIM","Module Current Version":"12.2.2.0_r123489_1","Module Latest Available Version":"12.2.2.0_r123489_1","Module Set with Latest Version":"Yes"}]`
)

func healthTestNow(t *testing.T) (time.Time, *time.Location) {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(2026, 10, 18, 20, 20, 0, 0, time.UTC), loc
}

func mustRows(t *testing.T, raw string) []guardiumReportRow {
	t.Helper()
	rows, rerr := parseHealthReportRows([]byte(raw))
	if rerr != nil {
		t.Fatalf("parseHealthReportRows: %v", rerr)
	}
	return rows
}

func entityByKey(t *testing.T, list []healthEntity, key string) healthEntity {
	t.Helper()
	for _, e := range list {
		if e.Key == key {
			return e
		}
	}
	t.Fatalf("varlık %q bulunamadı: %+v", key, list)
	return healthEntity{}
}

func TestParseHealthReportRows(t *testing.T) {
	rows := mustRows(t, fixtureManagedUnits)
	if len(rows) != 2 || rows[0].get("unit ip") != "192.0.2.8" || rows[1].get("Unit_IP") != "192.0.2.9" {
		t.Fatalf("satırlar beklenen gibi değil (anahtar araması boşluk/büyük harf duyarsız olmalı): %+v", rows)
	}
	if rows := mustRows(t, `{"Message":"The Query did not retrieve any records"}`); len(rows) != 0 {
		t.Fatalf("kayıt yok yanıtı boş sonuç olmalı: %+v", rows)
	}
	if rows := mustRows(t, ``); len(rows) != 0 {
		t.Fatalf("boş yanıt boş sonuç olmalı: %+v", rows)
	}
	_, rerr := parseHealthReportRows([]byte(`{"ErrorCode":"23","ErrorMessage":"create_online_report: One or more report parameters missing - hostLike,tapMessageLike One or more report parameter is missing"}`))
	if rerr == nil || len(rerr.Missing) != 2 || rerr.Missing[0] != "hostLike" || rerr.Missing[1] != "tapMessageLike" {
		t.Fatalf("eksik parametreler çıkarılmalı: %+v", rerr)
	}
	if _, rerr := parseHealthReportRows([]byte(`<html>`)); rerr == nil {
		t.Fatal("JSON olmayan yanıt hata olmalı")
	}
	wrapped := mustRows(t, `{"data":[{"a":1,"b":null,"c":"x"}]}`)
	if len(wrapped) != 1 || wrapped[0].get("a") != "1" || wrapped[0].get("c") != "x" {
		t.Fatalf("data sarmalayıcısı çözülmeli: %+v", wrapped)
	}
}

func TestParseHealthReportTime(t *testing.T) {
	_, loc := healthTestNow(t)
	got, ok := parseHealthReportTime("2026-10-18 23:19:29", loc)
	if !ok || !got.Equal(time.Date(2026, 10, 18, 20, 19, 29, 0, time.UTC)) {
		t.Fatalf("yerel saat UTC'ye çevrilmeli: %v %v", got, ok)
	}
	for _, raw := range []string{"", "N/A", "n_a", "0000-00-00 00:00:00", "dün"} {
		if _, ok := parseHealthReportTime(raw, loc); ok {
			t.Fatalf("%q zaman sayılmamalı", raw)
		}
	}
}

func TestUnitEntitiesFromManagedUnits(t *testing.T) {
	now, loc := healthTestNow(t)
	units := unitEntitiesFromManagedUnits("192.0.2.7", mustRows(t, fixtureManagedUnits), loc, now)
	if len(units) != 2 {
		t.Fatalf("iki birim beklenirdi: %+v", units)
	}
	collector := entityByKey(t, units, "192.0.2.8")
	if collector.Role != healthRoleCollector || collector.State != healthStateUp || collector.Name != "collector5.corp.example" || collector.ParentKey != "192.0.2.7" {
		t.Fatalf("toplayıcı up olmalı: %+v", collector)
	}
	if !collector.LastSeen.Equal(time.Date(2026, 10, 18, 20, 14, 30, 0, time.UTC)) {
		t.Fatalf("Last Ping son görülme olmalı: %v", collector.LastSeen)
	}
	if appNode := entityByKey(t, units, "192.0.2.9"); appNode.Role != healthRoleAppNode {
		t.Fatalf("app-node rolü: %+v", appNode)
	}

	// An offline unit is down; a unit with a stale ping is degraded; the "Not a Manager" placeholder is skipped.
	offline := mustRows(t, `[{"Host Name":"c1","Unit IP":"10.0.0.1","Unit Type":"Managed, Collector","Online":"0","Status":"offline","Last Ping":"2026-10-18 20:00:00"}]`)
	if e := unitEntitiesFromManagedUnits("cm", offline, loc, now)[0]; e.State != healthStateDown || e.Reason != reasonOffline {
		t.Fatalf("çevrimdışı birim down olmalı: %+v", e)
	}
	stale := mustRows(t, `[{"Host Name":"c2","Unit IP":"10.0.0.2","Unit Type":"Managed, Aggregator","Online":"1","Status":"online","Last Ping":"2026-10-18 22:30:00"}]`)
	if e := unitEntitiesFromManagedUnits("cm", stale, loc, now)[0]; e.State != healthStateDegraded || e.Reason != reasonPingStale || e.Role != healthRoleAggr {
		t.Fatalf("ping bayatsa degraded olmalı: %+v", e)
	}
	placeholder := mustRows(t, `[{"Host Name":"","Unit IP":"","Version":" Not a Manager ","Online":"-1"}]`)
	if got := unitEntitiesFromManagedUnits("cm", placeholder, loc, now); len(got) != 0 {
		t.Fatalf("yer tutucu satır atlanmalı: %+v", got)
	}
}

func TestStapEntitiesFromStatus(t *testing.T) {
	now, loc := healthTestNow(t)
	agents := stapEntitiesFromStatus("192.0.2.7", "192.0.2.8", "collector", mustRows(t, fixtureStapStatus), loc, now)
	if len(agents) != 2 {
		t.Fatalf("iki ajan beklenirdi (aynı ana makinedeki iki motor tek ajan): %+v", agents)
	}
	stap := entityByKey(t, agents, "192.0.2.8|192.0.2.128")
	if stap.State != healthStateUp || stap.Role != healthRoleStap || stap.ParentKey != "192.0.2.8" {
		t.Fatalf("S-TAP up olmalı: %+v", stap)
	}
	engines, _ := stap.Attrs["engines"].([]map[string]any)
	if len(engines) != 2 || stap.Attrs["ktap"] != true || stap.Attrs["tee"] != false {
		t.Fatalf("iki motor, KTAP evet, TEE hayır beklenirdi: %+v", stap.Attrs)
	}
	for _, e := range engines {
		if e["state"] != guardiumStatusState(e["status"].(string)) || (e["active"] == true) != (e["state"] == guardiumStateUp) {
			t.Fatalf("engine state code must follow its status: %+v", e)
		}
	}
	uc := entityByKey(t, agents, "192.0.2.8|couchbase:3:dbowner.corp.example:0:UC1")
	if uc.State != healthStateDown || uc.Reason != reasonInactive || uc.Role != healthRoleUC {
		t.Fatalf("pasif Universal Connector down olmalı: %+v", uc)
	}
	if !uc.LastSeen.Equal(time.Date(2026, 10, 2, 23, 54, 20, 0, time.UTC)) {
		t.Fatalf("son yanıt 2 Ekim 23:54:20Z olmalı: %v", uc.LastSeen)
	}

	if got := stapEntitiesFromStatus("cm", "u", "u", mustRows(t, fixtureStapPlaceholder), loc, now); len(got) != 0 {
		t.Fatalf("'Not an STAP UNIT' satırı ajan sayılmamalı: %+v", got)
	}

	partial := mustRows(t, `[
	 {"S-TAP Host":"h","Status":"Active","Last Response Received":"2026-10-18 23:19:29","DB Server Type":"a"},
	 {"S-TAP Host":"h","Status":"Inactive","Last Response Received":"2026-10-18 23:19:29","DB Server Type":"b"}]`)
	if e := stapEntitiesFromStatus("cm", "u", "u", partial, loc, now)[0]; e.State != healthStateDegraded || e.Reason != reasonEnginesPartial || e.Detail != "1/2" {
		t.Fatalf("motorların bir kısmı pasifse degraded olmalı: %+v", e)
	}
	staleResp := mustRows(t, `[{"S-TAP Host":"h","Status":"Active","Last Response Received":"2026-10-18 22:50:00","DB Server Type":"a"}]`)
	if e := stapEntitiesFromStatus("cm", "u", "u", staleResp, loc, now)[0]; e.State != healthStateDegraded || e.Reason != reasonResponseStale {
		t.Fatalf("Active ama yanıt bayatsa degraded olmalı: %+v", e)
	}
}

func TestGimEntities(t *testing.T) {
	_, loc := healthTestNow(t)
	collectors := map[string]string{"192.0.2.8": "192.0.2.8", "collector5.corp.example": "192.0.2.8"}
	clients := gimEntities("192.0.2.7", mustRows(t, fixtureGIMStatus), mustRows(t, fixtureGIMModules), collectors, loc)
	if len(clients) != 1 {
		t.Fatalf("tek GIM istemcisi beklenirdi: %+v", clients)
	}
	c := clients[0]
	if c.State != healthStateUp || c.ParentKey != "192.0.2.8" || c.Version != "12.2.2.0_r123489_1" || c.Attrs["client_ip"] != "192.0.2.128" {
		t.Fatalf("GIM istemcisi up, STAP modülünün raporladığı toplayıcıya bağlı olmalı: %+v", c)
	}
	outdated, _ := c.Attrs["outdated"].([]map[string]any)
	if len(outdated) != 1 || outdated[0]["name"] != "STAP" {
		t.Fatalf("STAP modülü güncel değil olarak işaretlenmeli: %+v", c.Attrs["outdated"])
	}

	failed := strings.Replace(fixtureGIMStatus, `"GIM Module Name":"KTAP","GIM Module State":"INSTALLED"`, `"GIM Module Name":"KTAP","GIM Module State":"INSTALL_FAILED"`, 1)
	if e := gimEntities("cm", mustRows(t, failed), nil, collectors, loc)[0]; e.State != healthStateDown || e.Reason != reasonModuleFailed {
		t.Fatalf("başarısız modül down olmalı: %+v", e)
	}
	pending := strings.Replace(fixtureGIMStatus, `"GIM Module Name":"KTAP","GIM Module State":"INSTALLED"`, `"GIM Module Name":"KTAP","GIM Module State":"PENDING-UPDATE"`, 1)
	if e := gimEntities("cm", mustRows(t, pending), nil, collectors, loc)[0]; e.State != healthStateDegraded || e.Reason != reasonModulePending {
		t.Fatalf("sürmekte olan modül degraded olmalı: %+v", e)
	}
	if e := gimEntities("cm", mustRows(t, fixtureGIMStatus), nil, map[string]string{}, loc)[0]; e.ParentKey != "" {
		t.Fatalf("toplayıcı bulunamazsa üst boş kalmalı (CM altında): %+v", e)
	}
}

func TestGimModuleClass(t *testing.T) {
	for state, want := range map[string]string{
		"INSTALLED": "ok", "": "ok", "N/A": "ok", "FAILED": "failed", "INSTALL_FAILED": "failed", "ERROR": "failed",
		"PENDING-INSTALL": "pending", "PENDING-UPDATE": "pending", "IP": "pending", "IP-PR": "pending", "UPDATING": "pending",
	} {
		if got := gimModuleClass(state); got != want {
			t.Errorf("gimModuleClass(%q) = %s, want %s", state, got, want)
		}
	}
}

func TestStapAndGimEventsFromReport(t *testing.T) {
	now, loc := healthTestNow(t)
	rows := mustRows(t, `[
	 {"Timestamp":"2026-10-18 23:10:00","S-TAP Host":"192.0.2.128","Event Type":"ERROR","Tap Message":"Connection to collector lost"},
	 {"Timestamp":"2026-10-18 23:11:00","S-TAP Host":"192.0.2.128","Event Type":"INFO","Tap Message":"S-TAP started"}]`)
	events := stapEventsFromReport("cm", "192.0.2.8", rows, loc, now)
	if len(events) != 2 {
		t.Fatalf("iki olay beklenirdi: %+v", events)
	}
	if events[0].Severity != healthSevWarning || events[1].Severity != healthSevInfo {
		t.Fatalf("önem dereceleri: %+v", events)
	}
	if !events[0].TS.Equal(time.Date(2026, 10, 18, 20, 10, 0, 0, time.UTC)) || events[0].Key != "192.0.2.8|192.0.2.128" || !strings.Contains(events[0].Message, "Connection to collector lost") {
		t.Fatalf("olay zamanı/anahtarı/iletisi: %+v", events[0])
	}
	again := stapEventsFromReport("cm", "192.0.2.8", rows, loc, now.Add(time.Hour))
	if again[0].EventID != events[0].EventID || again[0].EventID == events[1].EventID {
		t.Fatal("olay kimliği aynı olay için kararlı, farklı olaylar için farklı olmalı (tekrar okumada çift kayıt olmasın)")
	}

	// Unknown columns: the message is derived from the whole row and if there is no time the round time is used.
	unknown := stapEventsFromReport("cm", "u", mustRows(t, `[{"Foo":"bar","Baz":"qux"}]`), loc, now)
	if len(unknown) != 1 || !unknown[0].TS.Equal(now) || !strings.Contains(unknown[0].Message, "Foo=bar") {
		t.Fatalf("bilinmeyen kolonlar için yedek davranış: %+v", unknown)
	}

	gim := gimEventsFromReport("cm", mustRows(t, `[{"Event Time":"2026-10-18 22:00:00","Client Name":"dbowner.corp.example","Event Generator":"GIM","Event Description":"Failed to install module STAP"}]`), loc, now)
	if len(gim) != 1 || gim[0].Severity != healthSevWarning || gim[0].Name != "dbowner.corp.example" || gim[0].Source != healthEventGIM {
		t.Fatalf("GIM olayı: %+v", gim)
	}
	// The columns of the real "GIM Events List" report: Event Generator, Event Description, Event Time (no client column -> the generator is the entity name).
	real := gimEventsFromReport("cm", mustRows(t, `[{"Event Generator":"dbowner.corp.example","Event Description":"Connection to GIM server lost","Event Time":"2026-10-18 22:05:00"}]`), loc, now)
	if len(real) != 1 || real[0].Name != "dbowner.corp.example" || real[0].Severity != healthSevWarning || !real[0].TS.Equal(time.Date(2026, 10, 18, 19, 5, 0, 0, time.UTC)) {
		t.Fatalf("gerçek GIM Events List kolonları: %+v", real)
	}
	// The columns of the real "S-TAP Events" report: Host, Timestamp, Event Type, Tap Message; Guardium's S-TAP event templates carry error words.
	real2 := stapEventsFromReport("cm", "192.0.2.8", mustRows(t, `[
	 {"Host":"192.0.2.128","Timestamp":"2026-10-18 23:00:00","Event Type":"ERROR","Tap Message":"Cannot connect to the Guardium Server 192.0.2.8"},
	 {"Host":"192.0.2.128","Timestamp":"2026-10-18 23:01:00","Event Type":"INFO","Tap Message":"Tap Started"},
	 {"Host":"192.0.2.128","Timestamp":"2026-10-18 23:02:00","Event Type":"INFO","Tap Message":"Remote_server x is_not_available"},
	 {"Host":"192.0.2.128","Timestamp":"2026-10-18 23:03:00","Event Type":"INFO","Tap Message":"S-TAP registered with 192.0.2.8"}]`), loc, now)
	if len(real2) != 4 || real2[0].Severity != healthSevWarning || real2[1].Severity != healthSevInfo || real2[2].Severity != healthSevWarning || real2[3].Severity != healthSevInfo || real2[0].Name != "192.0.2.128" {
		t.Fatalf("gerçek S-TAP Events kolonları ve şablon iletileri: %+v", real2)
	}
}

func upEntity(kind, key string) healthEntity {
	return healthEntity{CMIP: "cm", Kind: kind, Key: key, Name: key, Role: healthRoleStap, ParentKey: "col", State: healthStateUp, Reason: reasonOK}
}

func prevOf(rows []healthStateRow) map[string]healthPrev {
	prev := map[string]healthPrev{}
	for _, r := range rows {
		prev[r.mapKey()] = healthPrev{Entity: r.healthEntity, Since: r.Since, FirstSeen: r.FirstSeen, LastUp: r.LastUp, LastDown: r.LastDown}
	}
	return prev
}

func TestApplyHealthTransitions(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 20, 0, 0, 0, time.UTC)
	ok := map[string]bool{healthScope(healthKindStap, "cm", "col"): true}

	// First observation: no event for a healthy entity; since = now; last_up = now.
	rows, events := applyHealthTransitions(t0, map[string]healthPrev{}, []healthEntity{upEntity(healthKindStap, "a")}, ok)
	if len(events) != 0 || len(rows) != 1 || !rows[0].Since.Equal(t0) || !rows[0].LastUp.Equal(t0) || knownTime(rows[0].LastDown) {
		t.Fatalf("ilk gözlem: rows=%+v events=%+v", rows, events)
	}

	// Unchanged state: since/first_seen is kept, last_up advances, no event.
	t1 := t0.Add(5 * time.Minute)
	rows2, events := applyHealthTransitions(t1, prevOf(rows), []healthEntity{upEntity(healthKindStap, "a")}, ok)
	if len(events) != 0 || !rows2[0].Since.Equal(t0) || !rows2[0].FirstSeen.Equal(t0) || !rows2[0].LastUp.Equal(t1) {
		t.Fatalf("değişmeyen durum: %+v %+v", rows2, events)
	}

	// up -> down: an event is produced; since = the device's last response; last_up = the last response.
	t2 := t1.Add(5 * time.Minute)
	down := upEntity(healthKindStap, "a")
	down.State, down.Reason = healthStateDown, reasonInactive
	down.LastSeen = t1.Add(2 * time.Minute)
	rows3, events := applyHealthTransitions(t2, prevOf(rows2), []healthEntity{down}, ok)
	if len(events) != 1 || events[0].FromState != healthStateUp || events[0].ToState != healthStateDown || events[0].Severity != healthSevWarning {
		t.Fatalf("up→down olayı: %+v", events)
	}
	if !rows3[0].Since.Equal(down.LastSeen) || !rows3[0].LastUp.Equal(down.LastSeen) || !rows3[0].LastDown.Equal(t2) || !rows3[0].FirstSeen.Equal(t0) {
		t.Fatalf("down satırı: %+v", rows3[0])
	}
	// For units, down counts as critical.
	unitDown := healthEntity{CMIP: "cm", Kind: healthKindUnit, Key: "u", Name: "u", State: healthStateDown, Reason: reasonOffline}
	if _, ev := applyHealthTransitions(t2, map[string]healthPrev{}, []healthEntity{unitDown}, ok); len(ev) != 1 || ev[0].Severity != healthSevCritical || ev[0].FromState != "" {
		t.Fatalf("ilk gözlemde down birim kritik olay üretmeli: %+v", ev)
	}

	// down -> up: a recovery event (info); last_down is kept; since = now.
	t3 := t2.Add(5 * time.Minute)
	rows4, events := applyHealthTransitions(t3, prevOf(rows3), []healthEntity{upEntity(healthKindStap, "a")}, ok)
	if len(events) != 1 || events[0].ToState != healthStateUp || events[0].Severity != healthSevInfo || !rows4[0].Since.Equal(t3) || !rows4[0].LastDown.Equal(t2) {
		t.Fatalf("down→up: rows=%+v events=%+v", rows4, events)
	}

	// If the scope cannot be verified (the collector could not be reached) the entity is carried "unknown" and no event is produced; when it comes back unknown->up produces no event either.
	t4 := t3.Add(5 * time.Minute)
	rows5, events := applyHealthTransitions(t4, prevOf(rows4), nil, map[string]bool{})
	if len(rows5) != 1 || rows5[0].State != healthStateUnknown || rows5[0].Reason != reasonParentUnreachable || len(events) != 0 {
		t.Fatalf("kapsam okunamadı: rows=%+v events=%+v", rows5, events)
	}
	t5 := t4.Add(5 * time.Minute)
	rows6, events := applyHealthTransitions(t5, prevOf(rows5), []healthEntity{upEntity(healthKindStap, "a")}, ok)
	if len(events) != 0 || rows6[0].State != healthStateUp {
		t.Fatalf("unknown→up olay üretmemeli: rows=%+v events=%+v", rows6, events)
	}

	// If the scope was read but the entity is not in the list it becomes "removed" (one event) and is not rewritten in later rounds.
	t6 := t5.Add(5 * time.Minute)
	rows7, events := applyHealthTransitions(t6, prevOf(rows6), nil, ok)
	if len(rows7) != 1 || rows7[0].State != healthStateRemoved || len(events) != 1 || events[0].ToState != healthStateRemoved {
		t.Fatalf("silinen varlık: rows=%+v events=%+v", rows7, events)
	}
	rows8, events := applyHealthTransitions(t6.Add(5*time.Minute), prevOf(rows7), nil, ok)
	if len(rows8) != 0 || len(events) != 0 {
		t.Fatalf("removed varlık tekrar yazılmamalı: %+v %+v", rows8, events)
	}
	// If a deleted entity comes back it starts like a new entity.
	rows9, _ := applyHealthTransitions(t6.Add(10*time.Minute), prevOf(rows7), []healthEntity{upEntity(healthKindStap, "a")}, ok)
	if len(rows9) != 1 || !rows9[0].FirstSeen.Equal(t6.Add(10*time.Minute)) {
		t.Fatalf("geri gelen varlık: %+v", rows9)
	}
}

func TestRunHealthReportHealsMissingParameters(t *testing.T) {
	gm := NewGuardiumManager(nil)
	_, loc := healthTestNow(t)
	var calls []map[string]any
	gm.healthRESTCall = func(_ context.Context, _, _, endpoint, method string, body []byte) ([]byte, int, error) {
		if endpoint != "/restAPI/online_report" || method != http.MethodPost {
			t.Fatalf("beklenmeyen çağrı: %s %s", method, endpoint)
		}
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, request)
		params, _ := request["reportParameter"].(map[string]any)
		if _, ok := params["zzzLike"]; !ok {
			return []byte(`{"ErrorCode":"23","ErrorMessage":"One or more report parameters missing - zzzLike One or more report parameter is missing"}`), http.StatusOK, nil
		}
		return []byte(`[{"Host Name":"h","Unit IP":"1.1.1.1"}]`), http.StatusOK, nil
	}
	rows, err := gm.runHealthReport(context.Background(), "1.1.1.1", "token", "Healing Probe Report", time.Now().Add(-time.Hour), time.Now(), loc)
	if err != nil || len(rows) != 1 {
		t.Fatalf("eksik parametre tamamlanıp yeniden denenmeli: rows=%v err=%v", rows, err)
	}
	if len(calls) != 2 {
		t.Fatalf("iki çağrı beklenirdi: %d", len(calls))
	}
	first, _ := calls[0]["reportParameter"].(map[string]any)
	if first["QUERY_FROM_DATE"] == nil || first["REMOTE_SOURCE"] != "%" || first["PARALLEL_QUERY"] != "TRUE" {
		t.Fatalf("standart rapor parametreleri gönderilmeli: %+v", first)
	}
	// The learned parameter is sent from the start in the next call.
	calls = nil
	if _, err := gm.runHealthReport(context.Background(), "1.1.1.1", "token", "Healing Probe Report", time.Now().Add(-time.Hour), time.Now(), loc); err != nil || len(calls) != 1 {
		t.Fatalf("öğrenilen parametre hatırlanmalı: calls=%d err=%v", len(calls), err)
	}
}

func TestRunHealthReportErrorKinds(t *testing.T) {
	gm := NewGuardiumManager(nil)
	_, loc := healthTestNow(t)
	cases := []struct {
		name    string
		status  int
		body    string
		err     error
		network bool
		auth    bool
	}{
		{"ağ hatası", 0, "", context.DeadlineExceeded, true, false},
		{"yetki", http.StatusUnauthorized, `{"error":"invalid_token"}`, nil, false, true},
		{"sunucu hatası", http.StatusBadGateway, `bad gateway`, nil, false, false},
	}
	for _, tc := range cases {
		gm.healthRESTCall = func(context.Context, string, string, string, string, []byte) ([]byte, int, error) {
			return []byte(tc.body), tc.status, tc.err
		}
		_, err := gm.runHealthReport(context.Background(), "x", "t", "Managed Units", time.Now().Add(-time.Hour), time.Now(), loc)
		rerr := asReportError(err)
		if rerr == nil || rerr.Network != tc.network || rerr.authFailure() != tc.auth {
			t.Errorf("%s: %+v", tc.name, rerr)
		}
	}
}

func TestReadHealthEntitiesComposesReports(t *testing.T) {
	gm := NewGuardiumManager(nil)
	now, loc := healthTestNow(t)
	gm.healthRESTCall = func(_ context.Context, address, _, _, _ string, body []byte) ([]byte, int, error) {
		var request struct {
			ReportName string `json:"reportName"`
		}
		_ = json.Unmarshal(body, &request)
		switch request.ReportName {
		case "Managed Units":
			return []byte(fixtureManagedUnits), http.StatusOK, nil
		case "S-TAP Status Monitor":
			if address == "192.0.2.8" {
				return []byte(fixtureStapStatus), http.StatusOK, nil
			}
			return []byte(fixtureStapPlaceholder), http.StatusOK, nil
		case "GIM Clients Status":
			return []byte(fixtureGIMStatus), http.StatusOK, nil
		case "GIM Installed Modules":
			return []byte(fixtureGIMModules), http.StatusOK, nil
		case "Unit Utilization Distribution":
			return []byte(`[{"Host Name":"centralalex.yourcompany.com","Low":"100","Medium":"0","High":"0"}]`), http.StatusOK, nil
		}
		return []byte(`{"Message":"The Query did not retrieve any records"}`), http.StatusOK, nil
	}
	healthCMNameCache.Delete("192.0.2.7")
	result := gm.readHealthEntities(context.Background(), GuardiumFullSettings{CmIP: "192.0.2.7", Name: "central"}, "token", loc, now)
	if result.CMError != nil || len(result.Warnings) != 0 {
		t.Fatalf("hata beklenmiyordu: %v %v", result.CMError, result.Warnings)
	}
	counts := map[string]int{}
	for _, e := range result.Entities {
		counts[e.Kind]++
	}
	// CM + 2 units; 2 agents on the collector (S-TAP + UC); 1 GIM client.
	if counts[healthKindUnit] != 3 || counts[healthKindStap] != 2 || counts[healthKindGIM] != 1 {
		t.Fatalf("varlık sayıları: %+v", counts)
	}
	cm := entityByKey(t, result.Entities, "192.0.2.7")
	if cm.Role != healthRoleCM || cm.State != healthStateUp || cm.Name != "central" {
		t.Fatalf("CM varlığı: %+v", cm)
	}
	// The name the user gave in the settings is kept; only the automatic "CM-<ip>" name is replaced with the real host name.
	healthCMNameCache.Delete("192.0.2.7")
	autoNamed := gm.readHealthEntities(context.Background(), GuardiumFullSettings{CmIP: "192.0.2.7", Name: "CM-192.0.2.7"}, "token", loc, now)
	if got := entityByKey(t, autoNamed.Entities, "192.0.2.7").Name; got != "centralalex.yourcompany.com" {
		t.Fatalf("otomatik CM adı gerçek ana makine adıyla değişmeli: %q", got)
	}
	for _, scope := range []string{"unit@192.0.2.7", "stap@192.0.2.7", "stap@192.0.2.8", "stap@192.0.2.9", "gim@192.0.2.7"} {
		if !result.OKScopes[scope] {
			t.Errorf("%s kapsamı doğrulanmış olmalı: %+v", scope, result.OKScopes)
		}
	}

	// If the CM cannot be reached a single entity (the CM, down/unreachable) is returned and no scope is verified: the agents are carried "unknown", not "down".
	gm.healthRESTCall = func(context.Context, string, string, string, string, []byte) ([]byte, int, error) {
		return nil, 0, context.DeadlineExceeded
	}
	unreachable := gm.readHealthEntities(context.Background(), GuardiumFullSettings{CmIP: "192.0.2.7"}, "token", loc, now)
	if unreachable.CMError == nil || len(unreachable.Entities) != 1 || unreachable.Entities[0].State != healthStateDown || unreachable.Entities[0].Reason != reasonUnreachable || len(unreachable.OKScopes) != 0 {
		t.Fatalf("CM erişilemezse: %+v", unreachable)
	}
	auth := NewGuardiumManager(nil)
	auth.healthRESTCall = func(context.Context, string, string, string, string, []byte) ([]byte, int, error) {
		return []byte(`{"error":"invalid_token"}`), http.StatusUnauthorized, nil
	}
	denied := auth.readHealthEntities(context.Background(), GuardiumFullSettings{CmIP: "192.0.2.7"}, "token", loc, now)
	if denied.Entities[0].State != healthStateDegraded || denied.Entities[0].Reason != reasonAuthFailed {
		t.Fatalf("yetki hatası CM'i down yapmamalı: %+v", denied.Entities[0])
	}
}

func TestReadHealthEntitiesOfflineUnitIsNotQueried(t *testing.T) {
	gm := NewGuardiumManager(nil)
	now, loc := healthTestNow(t)
	queried := map[string]bool{}
	gm.healthRESTCall = func(_ context.Context, address, _, _, _ string, body []byte) ([]byte, int, error) {
		var request struct {
			ReportName string `json:"reportName"`
		}
		_ = json.Unmarshal(body, &request)
		queried[address+"|"+request.ReportName] = true
		if request.ReportName == "Managed Units" {
			return []byte(`[{"Host Name":"c1","Unit IP":"10.0.0.1","Unit Type":"Managed, Collector","Online":"0","Status":"offline","Last Ping":"2026-10-18 22:00:00"}]`), http.StatusOK, nil
		}
		return []byte(`{"Message":"The Query did not retrieve any records"}`), http.StatusOK, nil
	}
	result := gm.readHealthEntities(context.Background(), GuardiumFullSettings{CmIP: "10.0.0.250"}, "token", loc, now)
	if queried["10.0.0.1|S-TAP Status Monitor"] || result.OKScopes["stap@10.0.0.1"] {
		t.Fatalf("çevrimdışı birime rapor çağrısı yapılmamalı ve kapsamı doğrulanmış sayılmamalı: %+v %+v", queried, result.OKScopes)
	}
	if !queried["10.0.0.250|S-TAP Status Monitor"] {
		t.Fatal("CM'in kendi S-TAP durumu okunmalı")
	}
}

func TestHealthResourceFindingsAreRoleAware(t *testing.T) {
	disk := 97.0
	free := 0.0
	at := time.Now().UTC()
	snmp := &GuardiumHealthMetrics{Status: "up", RootDisk: &disk}
	buffer := &GuardiumHealthBuffer{SampleAt: &at, FreeBuffer: &free}

	collector := healthResourceFindings(healthRoleCollector, snmp, buffer, healthDiskWarnPercent, healthBufferWarnFree)
	if len(collector) != 2 || collector[0].Metric != "root_disk" || collector[0].Severity != "critical" || collector[1].Metric != "free_buffer" || collector[1].Severity != "critical" {
		t.Fatalf("kollektörde disk ve boş tampon bulgusu beklenirdi: %+v", collector)
	}
	// Central Managers and application nodes have no sniffer: Buff Usage shows 0 but this is not a problem.
	for _, role := range []string{healthRoleCM, healthRoleAppNode, healthRoleAggr, healthRoleUnit} {
		found := healthResourceFindings(role, snmp, buffer, healthDiskWarnPercent, healthBufferWarnFree)
		if len(found) != 1 || found[0].Metric != "root_disk" {
			t.Fatalf("%s rolünde yalnızca disk bulgusu beklenirdi: %+v", role, found)
		}
	}
	// If SNMP is off there is no disk finding; an old Buff Usage sample does not count either.
	stale := at.Add(-time.Hour)
	if got := healthResourceFindings(healthRoleCollector, &GuardiumHealthMetrics{Status: "down", RootDisk: &disk}, &GuardiumHealthBuffer{SampleAt: &stale, FreeBuffer: &free}, 90, 20); len(got) != 0 {
		t.Fatalf("SNMP kapalıyken ve örnek eskiyken bulgu olmamalı: %+v", got)
	}
}

// The UI localises Guardium device / agent / engine states by code; the appliance's own status word only feeds the mapping.
func TestGuardiumStatusState(t *testing.T) {
	for in, want := range map[string]string{
		"Active": guardiumStateUp, " ONLINE ": guardiumStateUp, "connected": guardiumStateUp,
		"Inactive": guardiumStateDown, "Offline": guardiumStateDown, "disconnected": guardiumStateDown,
		"": guardiumStateUnknown, "unknown": guardiumStateUnknown, "Pending": guardiumStateUnknown,
	} {
		if got := guardiumStatusState(in); got != want {
			t.Errorf("guardiumStatusState(%q) = %q, want %q", in, got, want)
		}
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/notify/notifytest"
	"github.com/qubesight/control-plane/internal/testutil"
)

type alertEnv struct {
	gm    *GuardiumManager
	conn  clickhouse.Conn
	pg    *sql.DB
	audit *AuditService
	ns    *NotifyService
	sens  *SensitiveService
	eng   *AlertEngine
	smtp  *notifytest.SMTPServer
	chID  string
}

func newAlertEnv(t *testing.T, onlyRules ...string) alertEnv {
	t.Helper()
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	audit := NewAuditService(func() *sql.DB { return pg })
	ns := NewNotifyService(func() *sql.DB { return pg }, audit)
	ns.BackoffBase = 10 * time.Millisecond
	sens := NewSensitiveService(gm)
	eng := NewAlertEngine(gm, ns, audit, sens)
	eng.SafetyLagMS = 0
	eng.PublicURL = "https://qs.example"
	eng.assurance = &Assurance{GM: gm, Audit: audit, Notify: ns, Sensitive: sens, Alerts: eng}
	ctx := context.Background()
	if err := eng.SeedBuiltinRules(ctx); err != nil {
		t.Fatal(err)
	}
	if len(onlyRules) > 0 {
		args := make([]string, len(onlyRules))
		for i, r := range onlyRules {
			args[i] = "'" + r + "'"
		}
		if _, err := pg.Exec(`UPDATE alert_rules SET enabled = FALSE WHERE id NOT IN (` + strings.Join(args, ",") + `)`); err != nil {
			t.Fatal(err)
		}
	}
	srv := notifytest.StartSMTP(t, nil, false, "", "")
	_, port := srv.Addr()
	ch, err := ns.SaveChannel(ctx, "", smtpInput("sec-mail", "127.0.0.1", port, nil), "test")
	if err != nil {
		t.Fatal(err)
	}
	return alertEnv{gm: gm, conn: conn, pg: pg, audit: audit, ns: ns, sens: sens, eng: eng, smtp: srv, chID: ch.ID}
}

func (a alertEnv) alertsBy(t *testing.T, ruleID string) []Alert {
	t.Helper()
	list, _, err := a.eng.ListAlerts(context.Background(), AlertFilter{RuleID: ruleID, IncludeTest: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func (a alertEnv) outboxCount(t *testing.T, kind string) int {
	t.Helper()
	var n int
	q := `SELECT count(*) FROM notification_outbox`
	var args []any
	if kind != "" {
		q += ` WHERE kind = $1`
		args = append(args, kind)
	}
	if err := a.pg.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (a alertEnv) drainOutbox(t *testing.T) {
	t.Helper()
	for i := 0; i < 20; i++ {
		n, err := a.ns.ProcessDue(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

// catalogSeed places the sensitive objects (customers, payments, salary) into the inventory and the catalogue.
func (a alertEnv) catalogSeed(t *testing.T) {
	t.Helper()
	base := testEvent{db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1", tsAgo: 2 * time.Hour}
	var evs []testEvent
	for _, o := range []string{"customers", "payments", "salary", "orders"} {
		e := base
		e.user, e.verb, e.objects, e.sql = "seed", "SELECT", o, "SELECT 1 FROM "+o
		evs = append(evs, e)
	}
	insertEvents(t, a.conn, evs)
	if err := a.gm.dashRefresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.sens.Reclassify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func liveEvent(user, verb, objects, sqlText string) testEvent {
	return testEvent{user: user, verb: verb, objects: objects, sql: sqlText, db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1", ip: "10.9.9.9",
		tsAgo: time.Hour, receivedNow: true}
}

func TestBuiltinRulesSeedIdempotentAndEditable(t *testing.T) {
	env := newAlertEnv(t)
	ctx := context.Background()
	rules, err := env.eng.ListRules(ctx)
	if err != nil || len(rules) != len(builtinRules()) {
		t.Fatalf("yerleşik kurallar: %d/%d %v", len(rules), len(builtinRules()), err)
	}
	// A nil slice/map is written as an empty array/object, not JSON null: otherwise a restore from backup would hit the NOT NULL constraint.
	var nulls int
	if err := env.pg.QueryRow(`SELECT count(*) FROM alert_rules WHERE regulations = 'null'::jsonb OR channel_ids = 'null'::jsonb OR params = 'null'::jsonb`).Scan(&nulls); err != nil || nulls != 0 {
		t.Fatalf("alert_rules içinde JSON null var: %d %v", nulls, err)
	}
	// A user edit (severity + channel + threshold) is kept on re-seeding.
	del, _ := env.eng.GetRule(ctx, "sensitive-delete")
	if del.Severity != "critical" || !del.BuiltIn || len(del.Regulations) == 0 {
		t.Fatalf("yerleşik kural: %+v", del)
	}
	upd, err := env.eng.SaveRule(ctx, "sensitive-delete", RuleInput{Severity: "high", ChannelIDs: []string{env.chID}, Params: map[string]any{"ops": []any{"DELETE"}, "min_level": "medium"}}, "admin")
	if err != nil || upd.Severity != "high" || upd.Params["min_level"] != "medium" {
		t.Fatalf("güncelleme: %v %+v", err, upd)
	}
	if err := env.eng.SeedBuiltinRules(ctx); err != nil {
		t.Fatal(err)
	}
	again, _ := env.eng.GetRule(ctx, "sensitive-delete")
	if again.Severity != "high" || again.Params["min_level"] != "medium" {
		t.Fatalf("yeniden tohumlama kullanıcı ayarını ezdi: %+v", again)
	}
	// Validation and lifecycle.
	if _, err := env.eng.SaveRule(ctx, "sensitive-delete", RuleInput{Severity: "yüksek"}, "a"); err == nil {
		t.Fatal("geçersiz önem kabul edildi")
	}
	if _, err := env.eng.SaveRule(ctx, "sensitive-delete", RuleInput{Kind: "login_burst"}, "a"); err == nil {
		t.Fatal("kural türü değişti")
	}
	if _, err := env.eng.SaveRule(ctx, "login-burst", RuleInput{Params: map[string]any{"threshold": 1}}, "a"); err == nil {
		t.Fatal("geçersiz eşik kabul edildi")
	}
	if _, err := env.eng.SaveRule(ctx, "sensitive-off-hours", RuleInput{Params: map[string]any{"start_hour": 19, "end_hour": 8}}, "a"); err == nil {
		t.Fatal("geçersiz mesai saatleri kabul edildi")
	}
	if _, err := env.eng.SaveRule(ctx, "sensitive-delete", RuleInput{Params: map[string]any{"ops": []any{"DROPALL"}}}, "a"); err == nil {
		t.Fatal("geçersiz işlem kabul edildi")
	}
	if err := env.eng.DeleteRule(ctx, "sensitive-delete"); err == nil {
		t.Fatal("yerleşik kural silinebildi")
	}
	custom, err := env.eng.SaveRule(ctx, "", RuleInput{Name: "Finans masasında INSERT", Kind: "object_op", Category: AlertCatData, Severity: "medium", Params: map[string]any{"ops": []any{"INSERT"}, "min_level": "high"}}, "admin")
	if err != nil || custom.BuiltIn || custom.EnabledAt == nil {
		t.Fatalf("özel kural: %v %+v", err, custom)
	}
	if _, err := env.eng.SaveRule(ctx, "", RuleInput{Name: "Finans masasında INSERT", Kind: "object_op"}, "admin"); err == nil || !strings.Contains(err.Error(), "zaten") {
		t.Fatalf("ad çakışması: %v", err)
	}
	if _, err := env.eng.SaveRule(ctx, "", RuleInput{Name: "x", Kind: "yok"}, "admin"); err == nil {
		t.Fatal("bilinmeyen tür kabul edildi")
	}
	if err := env.eng.DeleteRule(ctx, custom.ID); err != nil {
		t.Fatal(err)
	}
}

func TestEventRulesRaiseDedupeAckResolveAndNotify(t *testing.T) {
	env := newAlertEnv(t, "sensitive-delete", "sensitive-insert", "sensitive-update", "audit-disabled", "priv-change", "login-burst")
	ctx := context.Background()
	// All rules go to this channel.
	for _, id := range []string{"sensitive-delete", "sensitive-insert", "sensitive-update", "audit-disabled", "priv-change", "login-burst"} {
		if _, err := env.eng.SaveRule(ctx, id, RuleInput{ChannelIDs: []string{env.chID}}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	env.catalogSeed(t)
	if err := env.eng.RunOnce(ctx); err != nil { // the cursor is set: the past is not evaluated
		t.Fatal(err)
	}
	if n, _, _ := env.eng.ListAlerts(ctx, AlertFilter{}); n != nil && len(n) != 0 {
		t.Fatalf("ilk turda geçmiş için alarm olmamalı: %d", len(n))
	}

	var evs []testEvent
	evs = append(evs,
		liveEvent("ali", "DELETE", "customers", "DELETE FROM customers WHERE id < 100"),
		liveEvent("ali", "DELETE", "customers", "DELETE FROM customers WHERE id > 900"),
		liveEvent("veli", "INSERT", "payments", "INSERT INTO payments VALUES (1)"),
		liveEvent("veli", "UPDATE", "salary", "UPDATE salary SET amount = 0"),
		liveEvent("dba1", "GRANT", "", "GRANT ALL ON payments TO attacker"),
	)
	mongo := liveEvent("root", "setParameter", "", `db.adminCommand({ setParameter: 1, auditAuthorizationSuccess: false })`)
	mongo.serverType, mongo.serverIP, mongo.db = "MONGODB", "10.0.0.9", "admin"
	evs = append(evs, mongo)
	for i := 0; i < 6; i++ {
		f := testEvent{reqType: "SESSION_CONNECT", user: "mallory", ip: "1.2.3.4", succeeded: "FALSE", serverType: "MSSQL", serverIP: "10.0.0.1", tsAgo: time.Minute, receivedNow: true}
		evs = append(evs, f)
	}
	// Out-of-scope events: an old event (>72 hours), a system account, a non-sensitive object.
	old := liveEvent("ali", "DELETE", "customers", "DELETE FROM customers")
	old.tsAgo = 100 * time.Hour
	evs = append(evs, old,
		liveEvent(`NT SERVICE\SQLTELEMETRY`, "DELETE", "customers", "DELETE FROM customers WHERE x=1"),
		liveEvent("ali", "DELETE", "orders", "DELETE FROM orders"))
	insertEvents(t, env.conn, evs)
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	del := env.alertsBy(t, "sensitive-delete")
	if len(del) != 1 {
		t.Fatalf("DELETE alarmı sayısı %d (eski olay, sistem hesabı ve hassas olmayan nesne alarm üretmemeli): %+v", len(del), del)
	}
	d := del[0]
	if d.Status != "open" || d.Severity != "critical" || d.Fingerprint != "object_op|crm|customers|DELETE" || d.EventCount != 2 || !strings.Contains(d.Title, "customers") {
		t.Fatalf("DELETE alarmı: %+v", d)
	}
	if lv := d.Evidence["level"]; lv != "high" || d.Evidence["operation"] != "DELETE" {
		t.Fatalf("kanıt: %+v", d.Evidence)
	}
	if b, ok := d.Evidence["basis"].([]any); !ok || len(b) == 0 {
		t.Fatalf("hassasiyet gerekçesi (basis) alarmda yok: %+v", d.Evidence)
	}
	for _, id := range []string{"sensitive-insert", "sensitive-update", "priv-change", "audit-disabled"} {
		if got := env.alertsBy(t, id); len(got) != 1 {
			t.Fatalf("%s alarmı: %d", id, len(got))
		}
	}
	ad := env.alertsBy(t, "audit-disabled")[0]
	if ad.Severity != "critical" || !strings.Contains(ad.Title, "MONGODB") || ad.Evidence["asset"] != "10.0.0.9" {
		t.Fatalf("audit kapatma alarmı: %+v", ad)
	}
	if rules, ok := ad.Evidence["matched_rules"].([]any); !ok || len(rules) == 0 || rules[0] != "mongo_audit_param" {
		t.Fatalf("eşleşen kural: %+v", ad.Evidence["matched_rules"])
	}
	lb := env.alertsBy(t, "login-burst")
	if len(lb) != 1 || lb[0].Evidence["user"] != "mallory" || lb[0].EventCount != 6 {
		t.Fatalf("giriş yoğunluğu: %+v", lb)
	}

	// Notifications are queued and delivered to the real SMTP; raw SQL is not sent.
	if n := env.outboxCount(t, "alert"); n != 6 {
		t.Fatalf("kuyruk: %d bildirim", n)
	}
	env.drainOutbox(t)
	mails := env.smtp.Mails()
	if len(mails) != 6 {
		t.Fatalf("teslim edilen e-posta: %d", len(mails))
	}
	var sawCritical bool
	for _, m := range mails {
		body := decodeMailBodies(m.Data)
		if strings.Contains(body, "DELETE FROM customers WHERE id") || strings.Contains(body, "GRANT ALL ON payments") {
			t.Fatalf("e-postada ham SQL var: %s", body)
		}
		if strings.Contains(m.Data, "CRITICAL") || strings.Contains(body, "CRITICAL") {
			sawCritical = true
		}
	}
	if !sawCritical {
		t.Fatal("kritik alarm e-postası bulunamadı")
	}

	// Repeating event: the same alarm is updated (event_count grows), no new notification goes.
	insertEvents(t, env.conn, []testEvent{liveEvent("ali", "DELETE", "customers", "DELETE FROM customers WHERE id = 5")})
	_ = env.gm.dashRefresh(ctx)
	_ = env.eng.RunOnce(ctx)
	del = env.alertsBy(t, "sensitive-delete")
	if len(del) != 1 || del[0].EventCount != 3 || env.outboxCount(t, "alert") != 6 {
		t.Fatalf("dedupe: alarm=%d count=%d kuyruk=%d", len(del), del[0].EventCount, env.outboxCount(t, "alert"))
	}

	// Acknowledge and resolve: a resolved notification goes; the next event opens a NEW alarm.
	if err := env.eng.Acknowledge(ctx, d.ID, "analyst1", "inceleniyor"); err != nil {
		t.Fatal(err)
	}
	if err := env.eng.Acknowledge(ctx, d.ID, "analyst1", ""); err == nil {
		t.Fatal("onaylı alarm yeniden onaylanabildi")
	}
	got, _ := env.eng.GetAlert(ctx, d.ID)
	if got.Status != "acknowledged" || got.AckBy != "analyst1" || got.AckNote != "inceleniyor" || got.AckAt == nil {
		t.Fatalf("onay: %+v", got)
	}
	if err := env.eng.Resolve(ctx, d.ID, "analyst1", "meşru bakım"); err != nil {
		t.Fatal(err)
	}
	if n := env.outboxCount(t, "resolve"); n != 1 {
		t.Fatalf("çözüldü bildirimi: %d", n)
	}
	insertEvents(t, env.conn, []testEvent{liveEvent("zed", "DELETE", "customers", "DELETE FROM customers WHERE id = 6")})
	_ = env.gm.dashRefresh(ctx)
	_ = env.eng.RunOnce(ctx)
	del = env.alertsBy(t, "sensitive-delete")
	if len(del) != 2 || del[0].Status != "open" || del[1].Status != "resolved" || del[1].Resolution != "manual" {
		t.Fatalf("çözüm sonrası yeni alarm: %+v", del)
	}
	if env.outboxCount(t, "alert") != 7 {
		t.Fatalf("yeni alarm bildirimi: %d", env.outboxCount(t, "alert"))
	}
	stats, _ := env.eng.Stats(ctx)
	if stats.Open < 5 || stats.RulesEnabled != 6 {
		t.Fatalf("istatistik: %+v", stats)
	}
	// Rule state: the match counters are processed.
	rules, _ := env.eng.ListRules(ctx)
	for _, r := range rules {
		if r.ID == "sensitive-delete" && (r.State == nil || r.State.TotalAlerts < 2 || r.State.LastOK == nil || !*r.State.LastOK) {
			t.Fatalf("kural durumu: %+v", r.State)
		}
	}
}

func TestStormProtectionAndSystemAccountPolicy(t *testing.T) {
	env := newAlertEnv(t, "sensitive-delete", "audit-disabled")
	ctx := context.Background()
	env.catalogSeed(t)
	// Storm: 5 different sensitive objects, at most 2 alarms per round.
	for i := 0; i < 5; i++ {
		_ = env.conn.Exec(ctx, "SELECT 1")
	}
	if _, err := env.pg.Exec(`UPDATE alert_rules SET max_alerts_per_cycle = 2 WHERE id = 'sensitive-delete'`); err != nil {
		t.Fatal(err)
	}
	seed := []testEvent{}
	for _, o := range []string{"customers1", "customers2", "customers3", "customers4", "customers5"} {
		e := testEvent{db: "crm", serverType: "MSSQL", serverIP: "10.0.0.1", tsAgo: 2 * time.Hour, user: "seed", verb: "SELECT", objects: o, sql: "SELECT 1"}
		seed = append(seed, e)
	}
	insertEvents(t, env.conn, seed)
	_ = env.gm.dashRefresh(ctx)
	if _, err := env.sens.Reclassify(ctx); err != nil {
		t.Fatal(err)
	}
	_ = env.eng.RunOnce(ctx)
	var evs []testEvent
	for i, o := range []string{"customers1", "customers2", "customers3", "customers4", "customers5"} {
		evs = append(evs, liveEvent("ali", "DELETE", o, "DELETE FROM "+o))
		evs[i].eventCount = i + 1
	}
	insertEvents(t, env.conn, evs)
	_ = env.gm.dashRefresh(ctx)
	_ = env.eng.RunOnce(ctx)
	alerts := env.alertsBy(t, "sensitive-delete")
	var storm, normal int
	for _, a := range alerts {
		if strings.HasPrefix(a.Fingerprint, "storm|") {
			storm++
			if !strings.Contains(a.Title, "3 ek eşleşme") {
				t.Fatalf("fırtına özeti: %+v", a)
			}
		} else {
			normal++
			// The highest-volume matches take priority.
			if !strings.Contains(a.Title, "customers5") && !strings.Contains(a.Title, "customers4") {
				t.Fatalf("beklenmeyen alarm: %s", a.Title)
			}
		}
	}
	if storm != 1 || normal != 2 {
		t.Fatalf("fırtına koruması: storm=%d normal=%d", storm, normal)
	}
	// System account: data rules exclude it, the audit-disable rule does not.
	sys := liveEvent(`NT SERVICE\SQLTELEMETRY`, "setParameter", "", `db.adminCommand({setParameter:1, auditAuthorizationSuccess:false})`)
	sys.serverType, sys.serverIP = "MONGODB", "10.0.0.9"
	insertEvents(t, env.conn, []testEvent{sys})
	_ = env.gm.dashRefresh(ctx)
	_ = env.eng.RunOnce(ctx)
	if got := env.alertsBy(t, "audit-disabled"); len(got) != 1 {
		t.Fatalf("sistem hesabı audit kapatma alarmı üretmeli: %d", len(got))
	}
}

func TestStatefulRulesRaiseAndAutoResolve(t *testing.T) {
	env := newAlertEnv(t, "health-no-channel", "source-silence")
	ctx := context.Background()
	// Close the channel -> a "no active channel" alarm opens.
	if _, err := env.ns.SaveChannel(ctx, env.chID, ChannelInput{Enabled: boolPtr(false)}, "t"); err != nil {
		t.Fatal(err)
	}
	// Assets: A silent (absent for 8 hours), B current, C sparse.
	hourly := func(asset string, hoursAgo ...int) []testEvent {
		var out []testEvent
		for _, h := range hoursAgo {
			out = append(out, testEvent{user: "u", verb: "SELECT", objects: "t", db: "d", serverType: "MSSQL", serverIP: asset, tsAgo: time.Duration(h)*time.Hour + 5*time.Minute})
		}
		return out
	}
	var evs []testEvent
	evs = append(evs, hourly("10.1.1.1", 8, 9, 10, 11, 12, 13, 14, 15)...) // A: last event ~8 hours ago
	evs = append(evs, hourly("10.1.1.2", 0, 1, 2, 3, 4, 5, 6, 7)...)       // B: current
	evs = append(evs, hourly("10.1.1.3", 3, 30)...)                        // C: seyrek (2 aktif saat)
	// D: a historical source imported by restore (no server identity -> the asset is "restore:..."); silent for 8 hours like A but no stream is expected.
	for _, h := range []int{8, 9, 10, 11, 12, 13, 14, 15} {
		evs = append(evs, testEvent{user: "u", verb: "SELECT", objects: "t", db: "d", serverType: "MSSQL", source: "restore:legacy-archive", tsAgo: time.Duration(h)*time.Hour + 5*time.Minute})
	}
	// E: a database with a server address but all of whose records were restored from the archive (2.0.74 lab: 192.0.2.243): it is not a live source, it is historical;
	// the row says where it came from (restore:...).
	for _, h := range []int{8, 9, 10, 11, 12, 13, 14, 15} {
		evs = append(evs, testEvent{user: "u", verb: "SELECT", objects: "t", db: "d", serverType: "MSSQL", serverIP: "10.1.1.4", source: "restore:legacy-archive", tsAgo: time.Duration(h)*time.Hour + 5*time.Minute})
	}
	insertEvents(t, env.conn, evs)
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	rep, err := env.eng.ComputeAssetHealth(ctx, map[string]any{"mode": "live"})
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]AssetHealth{}
	for _, a := range rep.Assets {
		status[a.Asset] = a
	}
	if status["10.1.1.1"].Status != "silent" || status["10.1.1.2"].Status != "ok" || status["10.1.1.3"].Status != "sparse_ok" {
		t.Fatalf("varlık sağlığı: A=%+v B=%+v C=%+v", status["10.1.1.1"], status["10.1.1.2"], status["10.1.1.3"])
	}
	if status["10.1.1.1"].SilentMinutes < 400 || status["10.1.1.1"].ExpectedMax >= status["10.1.1.1"].SilentMinutes || !status["10.1.1.3"].Sparse {
		t.Fatalf("sessizlik hesabı: %+v", status["10.1.1.1"])
	}
	// The silence of a source with a regular stream is "auditing may have been turned off"; a sparse or current source is not.
	if !status["10.1.1.1"].AuditOffSuspect || status["10.1.1.2"].AuditOffSuspect || status["10.1.1.3"].AuditOffSuspect {
		t.Fatalf("denetim kapalı şüphesi: A=%v B=%v C=%v", status["10.1.1.1"].AuditOffSuspect, status["10.1.1.2"].AuditOffSuspect, status["10.1.1.3"].AuditOffSuspect)
	}
	// restore: sources are historical: not counted as silent, produce no alarm, carry no "audit is off" suspicion (the same criterion as the alarm rule).
	if d := status["restore:legacy-archive"]; d.Status != "historical" || d.AuditOffSuspect {
		t.Fatalf("restore: kaynağı tarihsel olmalı: %+v", d)
	}
	if e := status["10.1.1.4"]; e.Status != "historical" || !e.ArchiveOnly || e.AuditOffSuspect || len(e.Origins) != 1 || e.Origins[0] != "restore:legacy-archive" {
		t.Fatalf("yalnız arşivden gelen sunucu tarihsel olmalı ve kaynağını göstermeli: %+v", e)
	}
	if a := status["10.1.1.1"]; a.ArchiveOnly || len(a.Origins) != 1 || strings.HasPrefix(a.Origins[0], "restore:") {
		t.Fatalf("canlı sunucunun kaynağı: %+v", a)
	}
	if rep.Assets[len(rep.Assets)-1].Status != "historical" {
		t.Fatalf("tarihsel kaynaklar listenin sonunda olmalı: %+v", rep.Assets[len(rep.Assets)-1])
	}
	// If the exclusion criterion is emptied the restore: source is also counted as silent.
	if all, err := env.eng.ComputeAssetHealth(ctx, map[string]any{"mode": "live", "exclude_assets_regex": ""}); err != nil {
		t.Fatal(err)
	} else {
		for _, a := range all.Assets {
			if (a.Asset == "restore:legacy-archive" || a.Asset == "10.1.1.4") && a.Status != "silent" {
				t.Fatalf("dışlama kapalıyken restore: kaynağı sessiz olmalı: %+v", a)
			}
		}
	}
	if rep.Mode != "live" {
		t.Fatalf("mod: %s", rep.Mode)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	nc := env.alertsBy(t, "health-no-channel")
	if len(nc) != 1 || nc[0].Status != "open" {
		t.Fatalf("kanal yok alarmı: %+v", nc)
	}
	sil := env.alertsBy(t, "source-silence")
	if len(sil) != 1 || sil[0].Fingerprint != "silence|10.1.1.1" || !strings.Contains(sil[0].Title, "10.1.1.1") {
		t.Fatalf("sessizlik alarmı: %+v", sil)
	}
	// Automatic resolution: the channel is enabled, source A sends logs again.
	if _, err := env.ns.SaveChannel(ctx, env.chID, ChannelInput{Enabled: boolPtr(true)}, "t"); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, env.conn, []testEvent{{user: "u", verb: "SELECT", objects: "t", db: "d", serverType: "MSSQL", serverIP: "10.1.1.1", tsAgo: time.Minute}})
	_ = env.gm.dashRefresh(ctx)
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"health-no-channel", "source-silence"} {
		a := env.alertsBy(t, id)[0]
		if a.Status != "resolved" || a.Resolution != "auto" || a.ResolvedBy != "system" {
			t.Fatalf("%s otomatik çözülmeli: %+v", id, a)
		}
	}
	// The resolved notification goes to the enabled channel.
	if env.outboxCount(t, "resolve") < 1 {
		t.Fatal("çözüldü bildirimi kuyruğa alınmadı")
	}
	// Archive mode: if there is no live stream the newest event of the reference data (no false alarm in an archive environment).
	if err := env.conn.Exec(ctx, `ALTER TABLE dash_asset_hourly UPDATE live_received = toDateTime64(0, 3) WHERE 1 SETTINGS mutations_sync = 1`); err != nil {
		t.Fatal(err)
	}
	arch, _ := env.eng.ComputeAssetHealth(ctx, map[string]any{"mode": "auto"})
	if arch.Mode != "archive" {
		t.Fatalf("canlı veri yokken mod arşiv olmalı: %s", arch.Mode)
	}
}

func TestBacktestAndSimulateProveRuleLogic(t *testing.T) {
	env := newAlertEnv(t, "sensitive-delete", "sensitive-insert", "audit-disabled", "login-burst", "priv-change")
	ctx := context.Background()
	for _, id := range []string{"sensitive-delete", "audit-disabled", "login-burst", "priv-change", "sensitive-insert"} {
		_, _ = env.eng.SaveRule(ctx, id, RuleInput{ChannelIDs: []string{env.chID}}, "admin")
	}
	env.catalogSeed(t)
	// Historical data: audit disable in Mongo 3 days ago, a delete on a sensitive table.
	hist := liveEvent("ali", "DELETE", "customers", "DELETE FROM customers")
	hist.tsAgo, hist.receivedNow = 72*time.Hour, false
	mg := liveEvent("root", "setParameter", "", `db.adminCommand({ setParameter: 1, auditAuthorizationSuccess: false })`)
	mg.tsAgo, mg.receivedNow, mg.serverType, mg.serverIP = 71*time.Hour, false, "MONGODB", "10.0.0.9"
	insertEvents(t, env.conn, []testEvent{hist, mg})
	_ = env.gm.dashRefresh(ctx)

	to := time.Now().UTC().Add(time.Hour)
	bt, err := env.eng.Backtest(ctx, "sensitive-delete", to.Add(-96*time.Hour), to, 10)
	if err != nil || bt.Total != 1 || !strings.Contains(bt.Matches[0].Title, "customers") {
		t.Fatalf("backtest (DELETE): %+v %v", bt, err)
	}
	bt, err = env.eng.Backtest(ctx, "audit-disabled", to.Add(-96*time.Hour), to, 10)
	if err != nil || bt.Total != 1 || !strings.Contains(bt.Matches[0].Title, "MONGODB") {
		t.Fatalf("backtest (audit): %+v %v", bt, err)
	}
	// Backtest has no side effects: it produces no alarm and no notification.
	if n, _, _ := env.eng.ListAlerts(ctx, AlertFilter{IncludeTest: true}); len(n) != 0 || env.outboxCount(t, "") != 0 {
		t.Fatalf("backtest yan etki bıraktı: alarm=%d kuyruk=%d", len(n), env.outboxCount(t, ""))
	}

	// Synthetic event: INSERT into a sensitive table -> matches.
	res, err := env.eng.Simulate(ctx, "sensitive-insert", SyntheticEvent{DBUser: "bob", Verb: "INSERT", SQL: "INSERT INTO payments VALUES (1)", Objects: "payments", DBName: "crm", ServerType: "MSSQL", ServerIP: "10.0.0.1"}, 1, false)
	if err != nil || !res.Matched || res.AlertID != 0 {
		t.Fatalf("simulate eşleşme: %+v %v", res, err)
	}
	// A non-sensitive table -> does not match and the reason is explained.
	res, _ = env.eng.Simulate(ctx, "sensitive-insert", SyntheticEvent{DBUser: "bob", Verb: "INSERT", Objects: "products", DBName: "crm", ServerType: "MSSQL", ServerIP: "10.0.0.1"}, 1, false)
	if res.Matched || !strings.Contains(res.Diagnosis, "kataloğunda yok") {
		t.Fatalf("simulate eşleşmemeli: %+v", res)
	}
	// The diagnosis is bilingual and names the level by its label, never the raw code.
	if !strings.Contains(res.DiagnosisEN, "not in the sensitive data catalog") || strings.Contains(res.Diagnosis, " high ") || strings.Contains(res.DiagnosisEN, " high ") {
		t.Fatalf("simulate diagnosis must be TR+EN with a level label: %+v", res)
	}
	// The audit-disable command matches for every engine; a benign command does not.
	scenarios := map[string]string{
		"MONGODB":    `db.adminCommand({ setParameter: 1, auditAuthorizationSuccess: false })`,
		"SQLSERVER":  "ALTER SERVER AUDIT [Audit-Logins] WITH (STATE = OFF)",
		"ORACLE":     "NOAUDIT SELECT TABLE BY hr",
		"POSTGRESQL": "ALTER SYSTEM SET pgaudit.log = 'none'",
		"MYSQL":      "SET GLOBAL audit_log_policy = 'NONE'",
		"COUCHBASE":  "POST /settings/audit auditdEnabled=false",
	}
	for eng, sqlText := range scenarios {
		r, err := env.eng.Simulate(ctx, "audit-disabled", SyntheticEvent{DBUser: "dba", Verb: "ALTER", SQL: sqlText, ServerType: eng, ServerIP: "10.0.0.50"}, 1, false)
		if err != nil || !r.Matched {
			t.Errorf("%s audit kapatma eşleşmeli: %+v %v", eng, r, err)
		}
	}
	if r, _ := env.eng.Simulate(ctx, "audit-disabled", SyntheticEvent{DBUser: "dba", Verb: "SELECT", SQL: "SELECT * FROM audit_log", ServerType: "MSSQL", ServerIP: "10.0.0.50"}, 1, false); r.Matched {
		t.Fatalf("iyi huylu komut eşleşmemeli: %+v", r)
	}
	// Density rule: matches when the repeat count reaches the threshold.
	if r, _ := env.eng.Simulate(ctx, "login-burst", SyntheticEvent{RequestType: "SESSION_CONNECT", DBUser: "mallory", ClientIP: "6.6.6.6", Succeeded: "FALSE", ServerType: "MSSQL", ServerIP: "10.0.0.1"}, 3, false); r.Matched {
		t.Fatalf("eşik altı eşleşmemeli: %+v", r)
	}
	if r, _ := env.eng.Simulate(ctx, "login-burst", SyntheticEvent{RequestType: "SESSION_CONNECT", DBUser: "mallory", ClientIP: "6.6.6.6", Succeeded: "FALSE", ServerType: "MSSQL", ServerIP: "10.0.0.1"}, 6, false); !r.Matched {
		t.Fatalf("eşik üstü eşleşmeli: %+v", r)
	}
	// Test with delivery: a TEST alarm is produced and delivered to the real SMTP (separates the alarm from the real counters).
	res, err = env.eng.Simulate(ctx, "audit-disabled", SyntheticEvent{DBUser: "root", Verb: "setParameter", SQL: scenarios["MONGODB"], ServerType: "MONGODB", ServerIP: "10.0.0.9"}, 1, true)
	if err != nil || !res.Matched || res.AlertID == 0 || res.Delivered != 1 {
		t.Fatalf("teslimatlı simulate: %+v %v", res, err)
	}
	a, _ := env.eng.GetAlert(ctx, res.AlertID)
	if !a.Test || !strings.HasPrefix(a.Title, "[TEST]") || a.Status != "open" {
		t.Fatalf("test alarmı: %+v", a)
	}
	env.drainOutbox(t)
	mails := env.smtp.Mails()
	if len(mails) != 1 || !strings.Contains(mails[0].Data, "TEST") {
		t.Fatalf("test alarm e-postası: %d", len(mails))
	}
	st, _ := env.eng.Stats(ctx)
	if st.Open != 0 || st.Total24h != 0 {
		t.Fatalf("test alarmları gerçek sayaçlara karışmamalı: %+v", st)
	}
	if list, _, _ := env.eng.ListAlerts(ctx, AlertFilter{}); len(list) != 0 {
		t.Fatalf("test alarmları varsayılan listede görünmemeli: %d", len(list))
	}
	// A state rule takes no synthetic event: the current state is evaluated without side effects (deliver=false -> no alarm/notification).
	before := env.outboxCount(t, "")
	if res, err := env.eng.Simulate(ctx, "health-no-channel", SyntheticEvent{}, 1, false); err != nil || res.AlertID != 0 || res.Delivered != 0 {
		t.Fatalf("durum kuralı denemesi: %+v %v", res, err)
	}
	if env.outboxCount(t, "") != before || len(env.alertsBy(t, "health-no-channel")) != 0 {
		t.Fatal("deliver=false durum denemesi yan etki bıraktı")
	}
	// Guardium policy alarm: a synthetic POLICY_VIOLATION (severity > 0) matches, an insignificant one (0) does not.
	if res, err := env.eng.Simulate(ctx, "guardium-policy-alert", SyntheticEvent{RequestType: "POLICY_VIOLATION", RuleDescription: "Hassas tabloya erişim", PolicyName: "PCI", Severity: "3", DBUser: "bob"}, 1, false); err != nil || !res.Matched {
		t.Fatalf("guardium_alert denemesi: %+v %v", res, err)
	}
	if res, err := env.eng.Simulate(ctx, "guardium-policy-alert", SyntheticEvent{RequestType: "POLICY_VIOLATION", RuleDescription: "x", Severity: "0"}, 1, false); err != nil || res.Matched {
		t.Fatalf("önemsiz politika olayı eşleşmemeli: %+v %v", res, err)
	}
	_ = fmt.Sprint
}

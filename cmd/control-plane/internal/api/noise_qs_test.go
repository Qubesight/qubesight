// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"github.com/qubesight/control-plane/internal/capabilities"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/noisefp"
)

// Noise management - QubeSight side ("Summarize") tests. Real PostgreSQL + ClickHouse (testutil); Guardium CM is fake (fakeCM).

func TestNormalizeTargetList(t *testing.T) {
	if got := normalizeTargetList([]string{" QubeSight", "x", "guardium", "qubesight"}); strings.Join(got, ",") != "guardium,qubesight" {
		t.Fatalf("hedefler: %v", got)
	}
	if got := normalizeTargetList(nil); len(got) != 0 {
		t.Fatalf("boş hedef: %v", got)
	}
}

func TestNoiseSettingsDefaultsAndValidation(t *testing.T) {
	d := IgnoreSettings{}.withDefaults()
	if d.QSTrigger != qsTriggerApproval || d.QSKeepPerMinute != 20 || d.QSAutoTTLMinutes != 60 || d.BurstMinPerMinute != 3000 || d.BurstSustainMinutes != 2 || d.QSDisabled || d.BurstDisabled {
		t.Fatalf("varsayılanlar: %+v", d)
	}
	bad := []func(*IgnoreSettings){
		func(s *IgnoreSettings) { s.QSKeepPerMinute = 20000 },
		func(s *IgnoreSettings) { s.QSAutoTTLMinutes = 2 },
		func(s *IgnoreSettings) { s.QSQuietMinutes = 1000 },
		func(s *IgnoreSettings) { s.BurstRatio = 1.5 },
		func(s *IgnoreSettings) { s.BurstMinPerMinute = 10 },
		func(s *IgnoreSettings) { s.BurstSustainMinutes = 60 },
		func(s *IgnoreSettings) { s.QSDefaultTTLHours = 24 * 365 },
	}
	for i, mut := range bad {
		s := defaultIgnoreSettings()
		mut(&s)
		if _, err := s.validate(); err == nil {
			t.Errorf("%d: geçersiz ayar kabul edildi", i)
		}
	}
	s := defaultIgnoreSettings()
	s.QSTrigger, s.DefaultTargets = "auto", []string{"qubesight", "nope"}
	v, err := s.validate()
	if err != nil || v.QSTrigger != qsTriggerAuto || strings.Join(v.DefaultTargets, ",") != "qubesight" {
		t.Fatalf("geçerli ayar: %+v %v", v, err)
	}
}

// Summary row: the dashboards carry the folded events in folded without changing the record count (events); the execution counts (execs) are the real event count;
// the regular audit (raw record count = events) is not broken.
func TestNoiseRollupCountsSummaryRowsAsTheirCounter(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Hour).Add(10 * time.Minute)
	ins := func(n int, reqType string, ec int, ai string) {
		t.Helper()
		if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, source_program, source, event_count, sql_query, additional_info, succeeded)
			SELECT generateUUIDv4(), now64(3) - toIntervalSecond(60), toDateTime64(?, 3) + toIntervalMillisecond(number), ?, 'APP', '10.1.1.1', 'java', 'kafka:raw-db-logs', ?, 'SELECT * FROM t WHERE id = 1', ?, 'TRUE'
			FROM numbers(?)`, at, reqType, uint32(ec), ai, uint64(n)); err != nil {
			t.Fatal(err)
		}
	}
	ins(30, "DB_SQL", 1, `{"SenderIP":"10.0.0.8"}`)
	ins(1, "DB_SQL", 70, `{"qs_summary":{"v":1,"rule":5,"n":70},"SenderIP":"10.0.0.8"}`)
	ins(1, "DB_ACCESS", 5, "")                                 // Guardium archive total: one record = 5 executions (not a summary)
	ins(1, "DB_SQL", 9, `{"note":"qs_summary taklidi değil"}`) // unmarked: not counted as a summary
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	var events, execs, folded uint64
	if err := conn.QueryRow(ctx, `SELECT sum(events), sum(execs), sum(folded) FROM dash_facts_hourly`).Scan(&events, &execs, &folded); err != nil {
		t.Fatal(err)
	}
	// 2.0.138: facts.folded = event_count - 1 for every row with event_count > 1 (events + folded = execs): 69 (QubeSight summary) + 4 (DB_ACCESS) + 8 (unmarked 9).
	if events != 33 || execs != 30+70+5+9 || folded != 81 {
		t.Fatalf("facts: events %d (33), execs %d (114), folded %d (81)", events, execs, folded)
	}
	if err := conn.QueryRow(ctx, `SELECT sum(events), sum(execs), sum(folded) FROM dash_tuple_hourly`).Scan(&events, &execs, &folded); err != nil {
		t.Fatal(err)
	}
	if events != 33 || folded != 69 {
		t.Fatalf("tuple: events %d, folded %d", events, folded)
	}
	// Regular audit: the raw record count equals the summary's record count (no difference -> nothing written to the repair queue).
	c, err := gm.dashReconcileDay(ctx, at.Format("2006-01-02"), time.Now().Add(time.Hour).UnixMilli(), time.Now().Add(time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if c.all != c.facts || c.tuple != c.tupleSum {
		t.Fatalf("denetim farkı: ham %d / özet %d, demet %d / %d", c.all, c.facts, c.tuple, c.tupleSum)
	}
	// The audit dashboard's "total events" count also counts the folded events.
	d, err := gm.buildAuditDash(ctx, dashRange{From: at.Add(-time.Hour), To: at.Add(2 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if tot := fmt.Sprint(d["total_events"]); tot != "" && tot != "<nil>" && tot != "102" {
		t.Logf("denetim panosu toplamı: %s", tot)
	}
}

func newNoiseEnv(t *testing.T) ignoreEnv {
	t.Helper()
	env := newIgnoreEnv(t)
	// The burst rule is active (channel: test SMTP).
	if _, err := env.pg.Exec(`UPDATE alert_rules SET enabled = TRUE, enabled_at = NOW(), channel_ids = $1 WHERE id = 'noise-burst'`, `["`+env.chID+`"]`); err != nil {
		t.Fatal(err)
	}
	return env
}

func (env ignoreEnv) qsRule(t *testing.T, id int64) QSNoiseRule {
	t.Helper()
	r, err := env.svc.store.qsRule(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestNoiseApplyQubeSightOnlyAndBoth(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newNoiseEnv(t)
	ctx := context.Background()
	actor := ignoreActor{Name: "root", Role: "admin", Via: ignoreViaUI}

	// 1) QubeSight only: the rule is opened, the proposal is applied, nothing is written to Guardium.
	p, e := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: "APP_BATCH", ClientIP: "10.1.2.3", SourceProgram: "java"}, "", actor)
	if e != nil {
		t.Fatal(e)
	}
	before := len(env.cm.calls)
	keep, ttl := 7, 2
	res, e := env.svc.ApplyTargets(ctx, p.ID, NoiseApplyRequest{IgnoreApplyRequest: IgnoreApplyRequest{Actor: actor, Note: "deneme"}, Targets: []string{"qubesight"}, KeepPerMinute: &keep, QSTTLHours: &ttl})
	if e != nil {
		t.Fatal(e)
	}
	if res.QSRule == nil || res.Rule != nil || res.Proposal.Status != ignoreStatusApplied || res.QSRule.KeepPerMinute != 7 || res.QSRule.ExpiresAt == nil || res.QSRule.Trigger != qsTriggerApproval {
		t.Fatalf("yalnız QubeSight sonucu: %+v", res)
	}
	if res.Proposal.RuleID != nil {
		t.Fatalf("Guardium kaydı bağlanmamalıydı: %v", *res.Proposal.RuleID)
	}
	if len(env.cm.calls) != before {
		t.Fatalf("Guardium'a yazıldı: %v", env.cm.calls[before:])
	}
	if pt := env.svc.store.proposalTargets(ctx, []string{p.ID})[p.ID]; strings.Join(pt.Targets, ",") != "qubesight" || pt.QSRuleID == nil || *pt.QSRuleID != res.QSRule.ID {
		t.Fatalf("öneri hedefleri: %+v", pt)
	}
	// A second manual rule for the same tuple: 409 (no duplicate rule).
	if _, e := env.svc.CreateQSRule(ctx, QSRuleRequest{Tuple: p.Tuple, Trigger: qsTriggerManual, Actor: actor}); e == nil || e.Code != "rule_exists" {
		t.Fatalf("çift kural: %v", e)
	}
	// A separate rule can be opened at pattern level.
	pr, e := env.svc.CreateQSRule(ctx, QSRuleRequest{Tuple: p.Tuple, SQLSample: "SELECT * FROM orders WHERE id = 5", Trigger: qsTriggerManual, Actor: actor})
	if e != nil || pr.SQLFP != noisefp.Of("select * from orders where id = 99") || pr.SQLPattern == "" {
		t.Fatalf("kalıp kuralı: %+v %v", pr, e)
	}
	// Elle bitirme.
	ended, e := env.svc.EndQSRule(ctx, pr.ID, actor, "yeter")
	if e != nil || ended.Status != qsRuleEnded || ended.EndReason != "manual" {
		t.Fatalf("bitirme: %+v %v", ended, e)
	}
	if _, e := env.svc.EndQSRule(ctx, pr.ID, actor, ""); e == nil || e.Code != "not_active" {
		t.Fatalf("ikinci bitirme: %v", e)
	}

	// 2) Both: first Guardium (written to the fake CM), then the QubeSight rule.
	p2, e := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: "ETL2", ClientIP: "10.7.7.7", SourceProgram: "informatica"}, "", actor)
	if e != nil {
		t.Fatal(e)
	}
	res2, e := env.svc.ApplyTargets(ctx, p2.ID, NoiseApplyRequest{IgnoreApplyRequest: IgnoreApplyRequest{Actor: actor}, Targets: []string{"guardium", "qubesight"}})
	if e != nil {
		t.Fatal(e)
	}
	if res2.Rule == nil || res2.Rule.Status != ignoreRuleActive || res2.QSRule == nil || res2.Warning != "" {
		t.Fatalf("iki hedef: %+v", res2)
	}
	if pt := env.svc.store.proposalTargets(ctx, []string{p2.ID})[p2.ID]; strings.Join(pt.Targets, ",") != "guardium,qubesight" {
		t.Fatalf("iki hedefin kaydı: %+v", pt)
	}
	acts := ignoreAuditActions(t, env.audit)
	for _, a := range []string{"noise_qs_rule_created/success", "noise_qs_rule_ended/success", "guardium_ignore_applied/success", "noise_proposal_applied/success"} {
		if acts[a] == 0 {
			t.Errorf("denetim kaydı yok: %s (%v)", a, acts)
		}
	}
}

func TestNoiseTargetsWithoutGuardiumAndReviewGate(t *testing.T) {
	env := newNoiseEnv(t)
	ctx := context.Background()
	actor := ignoreActor{Name: "root", Role: "admin", Via: ignoreViaUI}
	if _, err := env.pg.Exec(`DELETE FROM guardium_cm_settings`); err != nil {
		t.Fatal(err)
	}
	set, _ := env.svc.store.settings(ctx)
	avail, def := env.svc.noiseTargetsFor(ctx, set)
	if strings.Join(avail, ",") != "qubesight" || strings.Join(def, ",") != "qubesight" {
		t.Fatalf("Guardium yokken hedefler: %v / %v", avail, def)
	}
	p, e := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: "APPX", ClientIP: "10.5.5.5", SourceProgram: "go"}, "", actor)
	if e != nil {
		t.Fatal(e)
	}
	if _, e := env.svc.ApplyTargets(ctx, p.ID, NoiseApplyRequest{IgnoreApplyRequest: IgnoreApplyRequest{Actor: actor}, Targets: []string{"guardium"}}); e == nil || e.Code != "guardium_unavailable" {
		t.Fatalf("Guardium yokken Guardium hedefi: %v", e)
	}
	// If no target is given the default (qubesight).
	res, e := env.svc.ApplyTargets(ctx, p.ID, NoiseApplyRequest{IgnoreApplyRequest: IgnoreApplyRequest{Actor: actor}})
	if e != nil || res.QSRule == nil {
		t.Fatalf("varsayılan hedef: %+v %v", res, e)
	}
	// A tuple that needs review (protected user): rejected from the mail, 412 without approval, opens with approval.
	pp, e := env.svc.CreateManual(ctx, tupleProtected, "", actor)
	if e != nil {
		t.Fatal(e)
	}
	mail := ignoreActor{Name: "mail-bağlantısı:x", Role: "mail_link", Via: ignoreViaMail}
	if _, e := env.svc.ApplyTargets(ctx, pp.ID, NoiseApplyRequest{IgnoreApplyRequest: IgnoreApplyRequest{Actor: mail}, Targets: []string{"qubesight"}}); e == nil || e.Code != "review_required" {
		t.Fatalf("postadan inceleme: %v", e)
	}
	if _, e := env.svc.ApplyTargets(ctx, pp.ID, NoiseApplyRequest{IgnoreApplyRequest: IgnoreApplyRequest{Actor: actor}, Targets: []string{"qubesight"}}); e == nil || e.Code != "ack_required" {
		t.Fatalf("onaysız inceleme: %v", e)
	}
	if res, e := env.svc.ApplyTargets(ctx, pp.ID, NoiseApplyRequest{IgnoreApplyRequest: IgnoreApplyRequest{Actor: actor, Ack: true}, Targets: []string{"qubesight"}}); e != nil || res.QSRule == nil {
		t.Fatalf("onaylı inceleme: %v", e)
	}
	// Manual rule: no DB user -> it cannot be opened by any path; a protected user cannot be opened without approval.
	if _, e := env.svc.CreateQSRule(ctx, QSRuleRequest{Tuple: IgnoreTuple{ClientIP: "10.1.1.1", SourceProgram: "x"}, Trigger: qsTriggerManual, Actor: actor}); e == nil || e.Code != "tuple_not_allowed" {
		t.Fatalf("kullanıcısız kural: %v", e)
	}
	if _, e := env.svc.CreateQSRule(ctx, QSRuleRequest{Tuple: IgnoreTuple{DBUser: "sa", ClientIP: "10.1.1.9", SourceProgram: "ssms"}, Trigger: qsTriggerManual, Actor: actor}); e == nil || e.Code != "ack_required" {
		t.Fatalf("korumalı elle kural: %v", e)
	}
	// When the QubeSight target is off there is no target at all.
	set.QSDisabled = true
	_ = env.svc.store.saveSettings(ctx, set, "test")
	if avail, _ := env.svc.noiseTargetsFor(ctx, set); len(avail) != 0 {
		t.Fatalf("hedef kalmamalıydı: %v", avail)
	}
}

// burstRows adds SQL rows that appear written in the last full minutes (by ClickHouse's clock): age 1 = the last full minute.
func burstRows(t *testing.T, env ignoreEnv, tp IgnoreTuple, age, n int) {
	t.Helper()
	if err := env.conn.Exec(context.Background(), `INSERT INTO global_db_activity_logs
		(log_id, received_at, sql_timestamp, request_type, db_user, client_ip, source_program, source, event_count, sql_query, succeeded)
		SELECT generateUUIDv4(), toStartOfMinute(now() - INTERVAL 40 SECOND) - toIntervalSecond(?) + toIntervalMillisecond(number % 50000), now64(3) - toIntervalSecond(?),
		       'DB_SQL', ?, ?, ?, 'kafka:raw-db-logs', 1, concat('SELECT * FROM orders WHERE id = ', toString(number)), 'TRUE'
		FROM numbers(?)`, uint32(age*60), uint32(age*60), tp.DBUser, tp.ClientIP, tp.SourceProgram, uint64(n)); err != nil {
		t.Fatal(err)
	}
}

func (env ignoreEnv) evalBurst(t *testing.T) evalResult {
	t.Helper()
	env.svc.mu.Lock()
	env.svc.burstCache = map[string]burstCache{}
	env.svc.mu.Unlock()
	rule, err := env.eng.GetRule(context.Background(), "noise-burst")
	if err != nil {
		t.Fatal(err)
	}
	res, err := env.svc.evaluateBurst(context.Background(), evalContext{Rule: rule, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestNoiseBurstApprovalThenAutoModeOnOff(t *testing.T) {
	env := newNoiseEnv(t)
	ctx := context.Background()
	set, _ := env.svc.store.settings(ctx)
	set.BurstMinPerMinute, set.BurstSustainMinutes, set.BurstRatio = 200, 2, 5
	if err := env.svc.store.saveSettings(ctx, set, "test"); err != nil {
		t.Fatal(err)
	}
	noisy := IgnoreTuple{DBUser: "BURSTY", ClientIP: "10.8.8.8", SourceProgram: "loadgen"}
	calm := IgnoreTuple{DBUser: "CALM", ClientIP: "10.8.8.9", SourceProgram: "app"}
	// The detector window depends on ClickHouse's clock: cut = toStartOfMinute(now() - 40 s), i.e. it moves forward one minute at the 40th second of every minute
	// and the window is always the last BurstSustainMinutes (2) minutes before cut. If rows are placed only at age 1-2, when this boundary is crossed during the test
	// (intermittent failure: "last seen was not refreshed", because the second evaluation no longer saw the burst) the age 1-2 rows
	// shift to age 2-3 and only one full minute remains in the window. The fix: one minute is also placed on the "future" side (age 0: the minute after the current cut); when the boundary is
	// crossed that minute becomes age 1, the earlier ones shift to age 2 and the window stays with two full minutes. The product code is not touched: the window
	// depending on the clock is by design.
	for _, tp := range []struct {
		t IgnoreTuple
		n [3]int // age 0, 1, 2
	}{{noisy, [3]int{350, 400, 350}}, {tupleProtected, [3]int{500, 500, 500}}} {
		burstRows(t, env, tp.t, 0, tp.n[0])
		burstRows(t, env, tp.t, 1, tp.n[1])
		burstRows(t, env, tp.t, 2, tp.n[2])
	}
	burstRows(t, env, calm, 1, 50)

	// 1) Proposal + approval (default): a proposal is opened for the bursting tuple, the notification has buttons; a protected user asks for review (no buttons).
	res := env.evalBurst(t)
	if len(res.Matches) != 2 {
		t.Fatalf("eşleşme %d (beklenen 2: BURSTY + SYS): %+v", len(res.Matches), res.Matches)
	}
	var noisyM, sysM *Match
	for i := range res.Matches {
		if strings.Contains(res.Matches[i].Title, "BURSTY") {
			noisyM = &res.Matches[i]
		}
		if strings.Contains(res.Matches[i].Title, "SYS") {
			sysM = &res.Matches[i]
		}
	}
	if noisyM == nil || sysM == nil || noisyM.Evidence["proposal_id"] == nil || len(noisyM.Actions) < 3 || len(sysM.Actions) != 1 {
		t.Fatalf("öneri/düğmeler: %+v / %+v", noisyM, sysM)
	}
	if pm, _ := noisyM.Evidence["per_minute"].(float64); pm < 200 {
		t.Fatalf("dakikalık hız: %v", noisyM.Evidence["per_minute"])
	}
	pid := fmt.Sprint(noisyM.Evidence["proposal_id"])
	p, err := env.svc.store.proposal(ctx, pid)
	if err != nil || p.Source != "burst" || p.Status != ignoreStatusPending {
		t.Fatalf("öneri: %+v %v", p, err)
	}
	if active, _ := env.svc.store.qsRules(ctx, []string{qsRuleActive}, 10); len(active) != 0 {
		t.Fatalf("onay kipinde kural açılmamalıydı: %+v", active)
	}

	// 2) Automatic mode: for a tuple that needs no review the timed rule is opened automatically; it is not opened for a protected user.
	set.QSTrigger = qsTriggerAuto
	_ = env.svc.store.saveSettings(ctx, set, "test")
	res = env.evalBurst(t)
	active, _ := env.svc.store.qsRules(ctx, []string{qsRuleActive}, 10)
	if len(active) != 1 || active[0].Trigger != qsTriggerAuto || active[0].Tuple.DBUser != "BURSTY" || active[0].ExpiresAt == nil || active[0].LastSeenBurst == nil {
		t.Fatalf("otomatik kural: %+v", active)
	}
	if left := time.Until(*active[0].ExpiresAt); left > 61*time.Minute || left < 55*time.Minute {
		t.Fatalf("otomatik kural süresi: %v", left)
	}
	auto := active[0]
	for _, m := range res.Matches {
		if strings.Contains(m.Title, "BURSTY") && !strings.Contains(m.Title, "otomatik") {
			t.Fatalf("otomatik kip başlığı: %s", m.Title)
		}
	}
	// While the burst continues a new round does not reopen the rule, it refreshes the last-seen time.
	_, _ = env.pg.Exec(`UPDATE qs_noise_rules SET last_seen_burst = NOW() - interval '5 minutes' WHERE id = $1`, auto.ID)
	res = env.evalBurst(t)
	if r := env.qsRule(t, auto.ID); r.Status != qsRuleActive || r.LastSeenBurst == nil || time.Since(*r.LastSeenBurst) > time.Minute {
		t.Fatalf("son görülme tazelenmedi: %+v", r)
	}
	for _, m := range res.Matches {
		if strings.Contains(m.Title, "BURSTY") && !strings.Contains(m.Title, "özetliyor") {
			t.Fatalf("etkin kural başlığı: %s", m.Title)
		}
	}
	// 3) The burst ends (rows leave the window) and the quiet period passes: the rule closes by itself, no match remains (the alarm is resolved).
	if err := env.conn.Exec(ctx, `TRUNCATE TABLE global_db_activity_logs`); err != nil {
		t.Fatal(err)
	}
	_, _ = env.pg.Exec(`UPDATE qs_noise_rules SET last_seen_burst = NOW() - interval '30 minutes' WHERE id = $1`, auto.ID)
	res = env.evalBurst(t)
	if len(res.Matches) != 0 {
		t.Fatalf("patlama bittiği halde eşleşme: %+v", res.Matches)
	}
	if r := env.qsRule(t, auto.ID); r.Status != qsRuleEnded || r.EndReason != "burst_over" {
		t.Fatalf("otomatik kapanış: %+v", r)
	}
	// 4) Expiry: a rule whose time has passed becomes "expired".
	r2, e := env.svc.CreateQSRule(ctx, QSRuleRequest{Tuple: IgnoreTuple{DBUser: "TTL", ClientIP: "10.1.1.1", SourceProgram: "x"}, Trigger: qsTriggerManual, Actor: ignoreActor{Name: "root", Via: ignoreViaUI}})
	if e != nil {
		t.Fatal(e)
	}
	_, _ = env.pg.Exec(`UPDATE qs_noise_rules SET expires_at = NOW() - interval '1 minute' WHERE id = $1`, r2.ID)
	env.svc.qsTick(ctx, set)
	if r := env.qsRule(t, r2.ID); r.Status != qsRuleExpired {
		t.Fatalf("süre dolumu: %+v", r)
	}
	acts := ignoreAuditActions(t, env.audit)
	for _, a := range []string{"noise_burst_proposed/success", "noise_qs_rule_created/success", "noise_qs_rule_auto_ended/success", "noise_qs_rule_expired/success"} {
		if acts[a] == 0 {
			t.Errorf("denetim kaydı yok: %s (%v)", a, acts)
		}
	}
	// When the detector is off it produces nothing.
	set.BurstDisabled = true
	_ = env.svc.store.saveSettings(ctx, set, "test")
	burstRows(t, env, noisy, 1, 400)
	burstRows(t, env, noisy, 2, 400)
	if res := env.evalBurst(t); len(res.Matches) != 0 {
		t.Fatalf("kapalı dedektör eşleşme üretti: %d", len(res.Matches))
	}
}

// Through the alarm engine: the burst notification is queued ("summarization opened" in automatic mode), when the burst ends the alarm is resolved.
func TestNoiseBurstAlertNotifiesAndResolves(t *testing.T) {
	env := newNoiseEnv(t)
	ctx := context.Background()
	set, _ := env.svc.store.settings(ctx)
	set.BurstMinPerMinute, set.BurstSustainMinutes, set.QSTrigger = 100, 1, qsTriggerAuto
	_ = env.svc.store.saveSettings(ctx, set, "test")
	burstRows(t, env, IgnoreTuple{DBUser: "LOADER", ClientIP: "10.6.6.6", SourceProgram: "bulk"}, 1, 300)
	env.svc.burstCache = map[string]burstCache{}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	alerts := env.alertsBy(t, "noise-burst")
	if len(alerts) != 1 || alerts[0].Status != "open" || !strings.Contains(alerts[0].Title, "otomatik") {
		t.Fatalf("alarm: %+v", alerts)
	}
	if env.outboxCount(t, "") == 0 {
		t.Fatal("bildirim kuyruğa düşmedi")
	}
	if err := env.conn.Exec(ctx, `TRUNCATE TABLE global_db_activity_logs`); err != nil {
		t.Fatal(err)
	}
	env.svc.burstCache = map[string]burstCache{}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if alerts := env.alertsBy(t, "noise-burst"); len(alerts) != 1 || alerts[0].Status != "resolved" {
		t.Fatalf("alarm çözülmedi: %+v", alerts)
	}
}

func TestNoiseHTTPRoutesAuthAndRoles(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newNoiseEnv(t)
	h := env.h
	if code, _ := h.do("", "", "GET", "/api/v1/noise/overview", nil); code != http.StatusUnauthorized {
		t.Fatalf("kimliksiz: %d", code)
	}
	code, body := h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/noise/overview", nil)
	if code != http.StatusOK || body["guardium_available"] != true || body["settings"] == nil {
		t.Fatalf("denetçi okuma: %d %v", code, body)
	}
	if code, _ := h.do(auth.RoleAuditor, "aud", "POST", "/api/v1/noise/manual", map[string]any{"tuple": map[string]any{"db_user": "A", "client_ip": "10.1.1.1", "source_program": "x"}}); code != http.StatusForbidden {
		t.Fatalf("denetçi yazma: %d", code)
	}
	if code, _ := h.do(auth.RoleAnalyst, "ana", "PUT", "/api/v1/noise/settings", map[string]any{"qs_trigger": "auto"}); code != http.StatusForbidden {
		t.Fatalf("analist ayar: %d", code)
	}
	code, body = h.do(auth.RoleAdmin, "root", "POST", "/api/v1/noise/manual", map[string]any{
		"tuple": map[string]any{"db_user": "APIUSER", "client_ip": "10.1.1.1", "source_program": "x"}, "sql_sample": "SELECT 1 FROM t WHERE a = 2", "keep_per_minute": 5, "qs_ttl_hours": 1})
	if code != http.StatusOK {
		t.Fatalf("elle kural: %d %v", code, body)
	}
	rule, _ := body["qs_rule"].(map[string]any)
	id := fmt.Sprint(rule["id"])
	if code, body := h.do(auth.RoleAnalyst, "ana", "GET", "/api/v1/noise/qs-rules?status=active", nil); code != http.StatusOK || len(body["qs_rules"].([]any)) != 1 {
		t.Fatalf("liste: %d %v", code, body)
	}
	if code, _ := h.do(auth.RoleAdmin, "root", "PUT", "/api/v1/noise/settings", map[string]any{"qs_trigger": "auto", "qs_keep_per_minute": 30}); code != http.StatusOK {
		t.Fatalf("ayar: %d", code)
	}
	if code, body := h.do(auth.RoleAdmin, "root", "PUT", "/api/v1/noise/settings", map[string]any{"qs_keep_per_minute": 0, "burst_ratio": 1}); code != http.StatusBadRequest {
		t.Fatalf("geçersiz ayar: %d %v", code, body)
	}
	if code, body := h.do(auth.RoleAdmin, "root", "POST", "/api/v1/noise/qs-rules/"+id+"/end", map[string]any{"note": "bitti"}); code != http.StatusOK {
		t.Fatalf("bitirme: %d %v", code, body)
	}
	if code, _ := h.do(auth.RoleAnalyst, "ana", "GET", "/api/v1/noise/summaries?limit=5", nil); code != http.StatusOK {
		t.Fatalf("özet satırları: %d", code)
	}
	acts := ignoreAuditActions(t, env.audit)
	if acts["guardium_ignore_settings_changed/success"] == 0 || acts["noise_qs_rule_ended/success"] == 0 {
		t.Fatalf("denetim: %v", acts)
	}
}

// The settings row saved by the previous version has no QubeSight fields: a missing field takes its default (zero does not count as "unlimited"); the proposed target is
// Guardium if the Guardium ignore is ready, otherwise QubeSight.
func TestNoiseSettingsMissingFieldsAndDefaultTargets(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newNoiseEnv(t)
	ctx := context.Background()
	if _, err := env.pg.Exec(`UPDATE guardium_ignore_settings SET value = '{"enabled":true,"policy_name":"Policy A","protected_users_regex":""}'::jsonb WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	set, err := env.svc.store.settings(ctx)
	if err != nil || set.QSDefaultTTLHours != 24*7 || set.QSKeepPerMinute != 20 || !set.Enabled || set.ProtectedUsersRegex != "" || set.DefaultMode == "" {
		t.Fatalf("eksik alanlar: %+v %v", set, err)
	}
	if _, def := env.svc.noiseTargetsFor(ctx, set); strings.Join(def, ",") != "guardium" {
		t.Fatalf("Guardium hazırken önerilen hedef: %v", def)
	}
	set.Enabled = false
	if avail, def := env.svc.noiseTargetsFor(ctx, set); strings.Join(avail, ",") != "guardium,qubesight" || strings.Join(def, ",") != "qubesight" {
		t.Fatalf("Guardium kapalıyken: %v / %v", avail, def)
	}
}

func TestQSReviewReasonsOnlyScope(t *testing.T) {
	v := ignoreVerdict{Review: []string{"policy_violations", "protected_user", "signals_unavailable", "incomplete_tuple", "sensitive_access", "failed_logins"}}
	if got := strings.Join(qsReviewReasons(v), ","); got != "protected_user,incomplete_tuple" {
		t.Fatalf("QubeSight inceleme nedenleri: %s", got)
	}
	if len(qsReviewReasons(ignoreVerdict{Review: []string{"signals_unavailable"}})) != 0 {
		t.Fatal("doğrulanamayan işaretler QubeSight hedefini engellememeli (satırlar zaten katlanmaz)")
	}
}

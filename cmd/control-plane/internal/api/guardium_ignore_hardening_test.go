// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/notify"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/guardiumsync"
)

// Proof of the independent review findings (EE-13 hardening): crash-resistant apply order, lock/detached-context behaviour, rollback ordering, the detector's
// limit/off behaviour, narrowing of the public responses, token/duration limits and audit records. Real PostgreSQL + ClickHouse; the Guardium CM is fake.

func adminActor() ignoreActor { return ignoreActor{Name: "ali", Role: "admin", Via: ignoreViaUI} }

func manualFor(t *testing.T, env ignoreEnv, tp IgnoreTuple) IgnoreProposal {
	t.Helper()
	p, e := env.svc.CreateManual(context.Background(), tp, "", adminActor())
	if e != nil {
		t.Fatalf("elle öneri: %v", e)
	}
	return p
}

func liveRuleStatuses() []string {
	return []string{ignoreRuleActive, ignoreRuleApplying, ignoreRuleRevertFailed}
}

func auditEventsOf(t *testing.T, a *AuditService, action string) []AuditEvent {
	t.Helper()
	_ = a.Flush(context.Background())
	evs, _, err := a.List(context.Background(), AuditFilter{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	var out []AuditEvent
	for _, ev := range evs {
		if ev.Action == action {
			out = append(out, ev)
		}
	}
	return out
}

func newReservation(tp IgnoreTuple, mode string) IgnoreRule {
	set := defaultIgnoreSettings()
	return IgnoreRule{Tuple: tp, TupleKey: tp.key(), Member: tp.member(""), Mode: mode, ActionName: set.ActionNames[mode], PolicyName: "Policy A",
		GroupDesc: set.groupDesc(mode), RuleDesc: set.ruleDesc(mode), CreatedBy: "ali", CreatedVia: ignoreViaUI}
}

// ---- Policies cache ----

// freshPolicyTables: ensureGuardiumPolicyTables runs once per package (sync.Once); since every test uses its own ClickHouse database, the marker is reset so that the tables are created in THIS test's
// database.
func freshPolicyTables(t *testing.T, gm *GuardiumManager) {
	t.Helper()
	policyTablesOnce = sync.Once{}
	if err := gm.ensureGuardiumPolicyTables(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestIgnorePruneCachedPolicyRulesDropsRulesThatNoLongerExistUpstream(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// The general refresh only adds: an ignore rule deleted from Guardium (rolled back) would remain in the cache as a ghost.
	env := newIgnoreEnv(t)
	ctx := context.Background()
	freshPolicyTables(t, env.gm)
	for _, r := range []struct {
		pol  string
		id   int64
		desc string
	}{{"Policy A", 100, "Log full details"}, {"Policy A", 200, "QubeSight Ignore (S-TAP session)"}, {"Policy A", 201, "QubeSight Ignore (S-TAP session)"}, {"Policy B", 300, "Başka politikanın kuralı"}} {
		if err := env.conn.Exec(ctx, `INSERT INTO guardium_policy_rules (policy_name, policy_id, rule_id, rule_description, rule_order) VALUES (?, 1, ?, ?, 1)`, r.pol, r.id, r.desc); err != nil {
			t.Fatal(err)
		}
	}
	count := func(policy string) uint64 {
		var n uint64
		_ = env.conn.QueryRow(ctx, `SELECT count() FROM guardium_policy_rules FINAL WHERE policy_name = ?`, policy).Scan(&n)
		return n
	}
	waitCount := func(policy string, want uint64) uint64 {
		var n uint64
		for i := 0; i < 50; i++ { // deletion is a mutation (asynchronous)
			if n = count(policy); n == want {
				return n
			}
			time.Sleep(200 * time.Millisecond)
		}
		return n
	}
	if err := pruneCachedPolicyRules(ctx, env.gm, "Policy A", []int64{100}); err != nil {
		t.Fatal(err)
	}
	if n := waitCount("Policy A", 1); n != 1 {
		t.Fatalf("yalnızca canlı kural (100) kalmalı: %d", n)
	}
	if n := count("Policy B"); n != 1 {
		t.Fatalf("başka politikaya dokunulmamalı: %d", n)
	}
	// If the policy has no rule left, all of it is deleted.
	if err := pruneCachedPolicyRules(ctx, env.gm, "Policy A", nil); err != nil {
		t.Fatal(err)
	}
	if n := waitCount("Policy A", 0); n != 0 {
		t.Fatalf("kural kalmadıysa önbellek boşalmalı: %d", n)
	}
	if n := count("Policy B"); n != 1 {
		t.Fatalf("başka politikaya dokunulmamalı: %d", n)
	}
}

// ---- depo ----

func TestIgnoreReserveRuleRateLimitIsRaceFreeAndFailedAttemptsDoNotCount(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	const limit = 2
	var wg sync.WaitGroup
	var mu sync.Mutex
	var ok, limited []int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tp := IgnoreTuple{DBUser: fmt.Sprintf("U%d", i), SourceProgram: "java", ClientIP: fmt.Sprintf("10.7.7.%d", i)}
			id, err := env.svc.store.reserveRule(ctx, newReservation(tp, ignoreModeSTAPSession), limit)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok = append(ok, id)
			case errors.Is(err, errIgnoreRateLimited):
				limited = append(limited, int64(i))
			default:
				t.Errorf("beklenmeyen hata: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if len(ok) != limit || len(limited) != 8-limit {
		t.Fatalf("eşzamanlı rezervasyonlar sınırı birlikte aşmamalı: %d kayıt açıldı, %d reddedildi", len(ok), len(limited))
	}
	// Failed attempts do not count toward the hourly limit: nothing was written to Guardium.
	if err := env.svc.store.failRule(ctx, ok[0], ignoreRuleFailed, "x", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.store.reserveRule(ctx, newReservation(IgnoreTuple{DBUser: "LATE", SourceProgram: "java", ClientIP: "10.7.7.99"}, ignoreModeSTAPSession), limit); err != nil {
		t.Fatalf("başarısız deneme sınırı tüketmemeli: %v", err)
	}
}

func TestIgnoreReserveRuleAllowsOneLiveRecordPerTupleAndMode(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	tp := IgnoreTuple{DBUser: "APP", SourceProgram: "java", ClientIP: "10.7.7.1"}
	id, err := env.svc.store.reserveRule(ctx, newReservation(tp, ignoreModeSTAPSession), 50)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.store.reserveRule(ctx, newReservation(tp, ignoreModeSTAPSession), 50); !errors.Is(err, errIgnoreRuleBusy) {
		t.Fatalf("aynı demet ve düzeyde ikinci canlı kayıt reddedilmeli: %v", err)
	}
	if _, err := env.svc.store.reserveRule(ctx, newReservation(tp, ignoreModeSQLSession), 50); err != nil {
		t.Fatalf("farklı düzey ayrı kayıttır: %v", err)
	}
	// A rolled-back record does not count as live: the bucket can be ignored again.
	if err := env.svc.store.activateRule(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if changed, err := env.svc.store.markReverted(ctx, id, ignoreRuleReverted, "ali", "", ""); err != nil || !changed {
		t.Fatalf("geri alma: %v %v", changed, err)
	}
	if _, err := env.svc.store.reserveRule(ctx, newReservation(tp, ignoreModeSTAPSession), 50); err != nil {
		t.Fatalf("geri alındıktan sonra yeniden alınabilmeli: %v", err)
	}
}

func TestIgnoreMarkRevertedIsConditional(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	id, _ := env.svc.store.reserveRule(ctx, newReservation(IgnoreTuple{DBUser: "APP", SourceProgram: "java", ClientIP: "10.7.7.1"}, ignoreModeSTAPSession), 50)
	_ = env.svc.store.activateRule(ctx, id, nil)
	if changed, err := env.svc.store.markReverted(ctx, id, ignoreRuleReverted, "ali", "ilk", ""); err != nil || !changed {
		t.Fatalf("ilk geri alma değişiklik yapmalı: %v %v", changed, err)
	}
	// A concurrent second operation (a rollback or an expiry) does not overwrite the result.
	if changed, _ := env.svc.store.markReverted(ctx, id, ignoreRuleExpired, "system", "ikinci", ""); changed {
		t.Fatal("sonlanmış kaydın sonucu ezilmemeli")
	}
	if changed, _ := env.svc.store.markReverted(ctx, id, ignoreRuleRevertFailed, "system", "", "hata"); changed {
		t.Fatal("sonlanmış kayıt revert_failed'a dönmemeli")
	}
	if r, _ := env.svc.store.rule(ctx, id); r.Status != ignoreRuleReverted || r.RevertNote != "ilk" {
		t.Fatalf("ilk sonuç korunmalı: %+v", r)
	}
	// A record that ended with a failed attempt (failed) is not reopened by any rollback operation.
	id2, _ := env.svc.store.reserveRule(ctx, newReservation(IgnoreTuple{DBUser: "APP2", SourceProgram: "java", ClientIP: "10.7.7.2"}, ignoreModeSTAPSession), 50)
	_ = env.svc.store.failRule(ctx, id2, ignoreRuleFailed, "x", nil)
	if changed, _ := env.svc.store.markReverted(ctx, id2, ignoreRuleReverted, "ali", "", ""); changed {
		t.Fatal("failed kayıt geri alınmış sayılmamalı")
	}
}

func TestIgnoreCloseStaleIsScopedToTheDetectorRuleAndNeverTouchesManualProposals(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	mk := func(user, rule, source string) IgnoreProposal {
		tp := IgnoreTuple{DBUser: user, SourceProgram: "java", ClientIP: "10.8.8." + fmt.Sprint(len(user))}
		id, _, err := env.svc.store.upsertProposal(ctx, IgnoreProposal{Fingerprint: "fp" + user, Tuple: tp, TupleKey: tp.key(), Mode: ignoreModeSTAPSession, Source: source, DetectorRule: rule})
		if err != nil {
			t.Fatal(err)
		}
		p, _ := env.svc.store.proposal(ctx, id)
		return p
	}
	a := mk("AAA", "rule-1", "detector")
	b := mk("BBBB", "rule-2", "detector")
	m := mk("CCCCC", "", "manual")
	// Empty candidate list: "none is excessive" -> only this rule's pending detector suggestions are closed (an empty list must not fall into a NULL trap like closing nothing).
	n, err := env.svc.store.closeStale(ctx, "rule-1", nil, "normale döndü")
	if err != nil || n != 1 {
		t.Fatalf("yalnız rule-1'in önerisi kapanmalı: %d %v", n, err)
	}
	for id, want := range map[string]string{a.ID: ignoreStatusClosed, b.ID: ignoreStatusPending, m.ID: ignoreStatusPending} {
		if p, _ := env.svc.store.proposal(ctx, id); p.Status != want {
			t.Errorf("%s: durum %s, beklenen %s", p.Tuple.DBUser, p.Status, want)
		}
	}
	// Aday listesindeki demet kapanmaz.
	if n, _ := env.svc.store.closeStale(ctx, "rule-2", []string{b.TupleKey}, ""); n != 0 {
		t.Fatalf("hâlâ aşırı olan demet kapanmamalı: %d", n)
	}
	if n, _ := env.svc.store.closeStale(ctx, "rule-2", []string{"baska"}, ""); n != 1 {
		t.Fatalf("listede olmayan kapanmalı: %d", n)
	}
}

func TestIgnoreReconcileMarksStuckApplyingRecordsForRevert(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	id, _ := env.svc.store.reserveRule(ctx, newReservation(IgnoreTuple{DBUser: "APP", SourceProgram: "java", ClientIP: "10.7.7.1"}, ignoreModeSTAPSession), 50)
	if n, _ := env.svc.store.reconcileStuckRules(ctx, 10*time.Minute); n != 0 {
		t.Fatalf("yeni kayıt (uygulama sürüyor olabilir) dokunulmamalı: %d", n)
	}
	if _, err := env.pg.Exec(`UPDATE guardium_ignore_rules SET created_at = NOW() - interval '11 minutes' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if n, _ := env.svc.store.reconcileStuckRules(ctx, 10*time.Minute); n != 1 {
		t.Fatalf("takılı kayıt revert_failed yapılmalı: %d", n)
	}
	if r, _ := env.svc.store.rule(ctx, id); r.Status != ignoreRuleRevertFailed || r.LastError == "" {
		t.Fatalf("revert_failed beklenir: %+v", r)
	}
}

func TestIgnoreStalePendingProposalsAreClosedByTheBackgroundLoop(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	old := manualFor(t, env, IgnoreTuple{DBUser: "OLD", SourceProgram: "java", ClientIP: "10.1.1.1"})
	fresh := manualFor(t, env, IgnoreTuple{DBUser: "FRESH", SourceProgram: "java", ClientIP: "10.1.1.2"})
	if _, err := env.pg.Exec(`UPDATE guardium_ignore_proposals SET updated_at = NOW() - interval '15 days' WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	env.svc.tick(ctx)
	if p, _ := env.svc.store.proposal(ctx, old.ID); p.Status != ignoreStatusClosed || p.DecidedVia != ignoreViaSystem {
		t.Fatalf("yenilenmeyen eski öneri kapanmalı: %+v", p)
	}
	if p, _ := env.svc.store.proposal(ctx, fresh.ID); p.Status != ignoreStatusPending {
		t.Fatalf("yeni öneri bekleyen kalmalı: %+v", p)
	}
}

func TestIgnoreManualUpsertCanTightenButNeverLoosenTheDetectorsReviewGate(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	tp := IgnoreTuple{DBUser: "BATCH", SourceProgram: "java", ClientIP: "10.7.7.1"}
	id, _, _ := env.svc.store.upsertProposal(ctx, IgnoreProposal{Fingerprint: "f", Tuple: tp, TupleKey: tp.key(), Mode: ignoreModeSTAPSession, Source: "detector", DetectorRule: "r",
		ReviewReq: true, ReviewReasons: []string{"policy_violations"}, Evidence: map[string]any{"recent_per_hour": float64(9000)}})
	id2, created, _ := env.svc.store.upsertProposal(ctx, IgnoreProposal{Fingerprint: "m", Tuple: tp, TupleKey: tp.key(), Mode: ignoreModeSTAPSession, Source: "manual", Evidence: map[string]any{"manual": true}})
	if id2 != id || created {
		t.Fatalf("aynı demet için tek açık öneri olmalı: %s %s %v", id, id2, created)
	}
	p, _ := env.svc.store.proposal(ctx, id)
	if !p.ReviewReq || len(p.ReviewReasons) != 1 || p.ReviewReasons[0] != "policy_violations" || p.Evidence["recent_per_hour"] != float64(9000) || p.DetectorRule != "r" {
		t.Fatalf("elle istek dedektörün incelemeli işaretini kaldıramaz ve kanıtını ezemez: %+v", p)
	}
}

// ---- service: apply order, lock and detached context ----

func TestIgnoreApplyKeepsGoingWhenTheRequestContextIsCancelled(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	p := manualFor(t, env, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The browser tab closes / the mail client drops the connection: the request context is cancelled WHILE the write to Guardium is in progress.
	env.cm.hook = func(method, endpoint string) {
		if method == http.MethodPost && strings.HasPrefix(endpoint, "/restAPI/group_member") {
			cancel()
		}
	}
	res, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e != nil {
		t.Fatalf("istek iptal olsa da uygulama tamamlanmalı: %v", e)
	}
	if ctx.Err() == nil {
		t.Fatal("test düzeneği: bağlam iptal edilmeliydi")
	}
	set := defaultIgnoreSettings()
	if len(env.cm.groupMembers(set.groupDesc(ignoreModeSTAPSession))) != 1 || env.cm.rule("Policy A", set.ruleDesc(ignoreModeSTAPSession)) == nil || len(env.cm.reinstalled) != 1 {
		t.Fatalf("Guardium durumu eksiksiz olmalı: %v %v", env.cm.ruleNames("Policy A"), env.cm.reinstalled)
	}
	bg := context.Background()
	if r, _ := env.svc.store.rule(bg, res.Rule.ID); r.Status != ignoreRuleActive {
		t.Fatalf("kayıt etkin olmalı: %+v", r)
	}
	if pr, _ := env.svc.store.proposal(bg, p.ID); pr.Status != ignoreStatusApplied {
		t.Fatalf("öneri uygulanmış olmalı: %+v", pr)
	}
}

func TestIgnoreRevertKeepsGoingWhenTheRequestContextIsCancelled(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	p := manualFor(t, env, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"})
	res, e := env.svc.Apply(context.Background(), p.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.cm.hook = func(method, endpoint string) {
		if method == http.MethodDelete && strings.HasPrefix(endpoint, "/restAPI/rule") {
			cancel()
		}
	}
	if _, e := env.svc.Revert(ctx, res.Rule.ID, adminActor(), "iptal edilen istek"); e != nil {
		t.Fatalf("geri alma tamamlanmalı: %v", e)
	}
	if r, _ := env.svc.store.rule(context.Background(), res.Rule.ID); r.Status != ignoreRuleReverted {
		t.Fatalf("kayıt reverted olmalı: %+v", r)
	}
	set := defaultIgnoreSettings()
	if len(env.cm.groupMembers(set.groupDesc(ignoreModeSTAPSession))) != 0 || env.cm.rule("Policy A", set.ruleDesc(ignoreModeSTAPSession)) != nil {
		t.Fatalf("Guardium temizlenmeli: %v", env.cm.ruleNames("Policy A"))
	}
}

func TestIgnoreInterruptedApplyLeavesATraceThatTheBackgroundLoopRevertsAutomatically(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	set := defaultIgnoreSettings()
	tp := IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"}
	p := manualFor(t, env, tp)
	// The process died AFTER writing to Guardium but before activating the record: the record is "applying", the member + rule exist in Guardium, the suggestion is "applying".
	g, err := env.gm.newIgnoreGuardium(ctx)
	if err != nil {
		t.Fatal(err)
	}
	groupDesc, ruleDesc := set.groupDesc(ignoreModeSTAPSession), set.ruleDesc(ignoreModeSTAPSession)
	if _, err := g.ensureGroup(ctx, set, groupDesc); err != nil {
		t.Fatal(err)
	}
	if err := g.addMember(ctx, groupDesc, tp.member("")); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ensureRule(ctx, "Policy A", ruleDesc, groupDesc, set.ActionNames[ignoreModeSTAPSession]); err != nil {
		t.Fatal(err)
	}
	rid, err := env.svc.store.reserveRule(ctx, newReservation(tp, ignoreModeSTAPSession), 50)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := env.svc.store.claimProposal(ctx, p.ID); !ok {
		t.Fatal("öneri talep edilemedi")
	}
	if _, err := env.pg.Exec(`UPDATE guardium_ignore_rules SET created_at = NOW() - interval '11 minutes' WHERE id = $1`, rid); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pg.Exec(`UPDATE guardium_ignore_proposals SET claimed_at = NOW() - interval '11 minutes' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	// Background round: a stuck suggestion returns to pending, a stuck record is rolled back, Guardium is cleaned up.
	env.svc.tick(ctx)
	if r, _ := env.svc.store.rule(ctx, rid); r.Status != ignoreRuleReverted {
		t.Fatalf("yarım kalan uygulama otomatik geri alınmalı: %+v", r)
	}
	if len(env.cm.groupMembers(groupDesc)) != 0 || env.cm.rule("Policy A", ruleDesc) != nil {
		t.Fatalf("Guardium temizlenmeli: %v %v", env.cm.groupMembers(groupDesc), env.cm.ruleNames("Policy A"))
	}
	if pr, _ := env.svc.store.proposal(ctx, p.ID); pr.Status != ignoreStatusPending {
		t.Fatalf("takılı öneri yeniden bekleyen olmalı: %+v", pr)
	}
	if u := env.cm.unsafeStates(); len(u) != 0 {
		t.Fatalf("güvensiz durum: %v", u)
	}
}

func TestIgnorePolicyLockedApplyAndRevertDoNotChangeAnyState(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	set := defaultIgnoreSettings()
	p := manualFor(t, env, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"})
	// Another process locked the policy.
	lease, err := env.gm.GetSyncEngine().LeaseMgr.Acquire(guardiumsync.TargetTypePolicy, "Policy A", "baska-islem", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e == nil || e.Code != "policy_locked" || !e.Transient || e.Status != http.StatusConflict {
		t.Fatalf("kilitliyken uygulama geçici policy_locked vermeli: %v", e)
	}
	if env.cm.callCount("POST") != 0 || env.cm.callCount("PUT") != 0 || env.cm.callCount("DELETE") != 0 {
		t.Fatalf("kilitliyken Guardium'a hiçbir şey yazılmamalı: %v", env.cm.calls)
	}
	if pr, _ := env.svc.store.proposal(ctx, p.ID); pr.Status != ignoreStatusPending {
		t.Fatalf("öneri bekleyen kalmalı: %+v", pr)
	}
	if live, _ := env.svc.store.rules(ctx, liveRuleStatuses(), 10); len(live) != 0 {
		t.Fatalf("canlı kayıt kalmamalı: %+v", live)
	}
	// When the lock is released it is applied; afterwards a rollback while locked does NOT CHANGE the state (it does not fall to revert_failed, it can be retried).
	if err := env.gm.GetSyncEngine().LeaseMgr.Release(lease.ID); err != nil {
		t.Fatal(err)
	}
	res, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e != nil {
		t.Fatal(e)
	}
	if _, err := env.gm.GetSyncEngine().LeaseMgr.Acquire(guardiumsync.TargetTypePolicy, "Policy A", "baska-islem", 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	callsBefore := len(env.cm.calls)
	if _, e := env.svc.Revert(ctx, res.Rule.ID, adminActor(), ""); e == nil || e.Code != "policy_locked" || !e.Transient {
		t.Fatalf("kilitliyken geri alma geçici policy_locked vermeli: %v", e)
	}
	if r, _ := env.svc.store.rule(ctx, res.Rule.ID); r.Status != ignoreRuleActive || r.LastError != "" {
		t.Fatalf("kilit yüzünden kayıt durumu değişmemeli: %+v", r)
	}
	if len(env.cm.calls) != callsBefore {
		t.Fatalf("kilitliyken Guardium'a dokunulmamalı: %v", env.cm.calls[callsBefore:])
	}
	_ = set
}

func TestIgnoreApplyThatCannotFullyRollBackLeavesATraceThatIsRetriedUntilClean(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	set := defaultIgnoreSettings()
	tp := IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"}
	p := manualFor(t, env, tp)
	// The action cannot be added (the rule is deleted back) and the member cannot be removed from the group either: the rollback cannot complete.
	env.cm.failOn["POST /restAPI/rule_action*"] = "action refused"
	env.cm.failOn["DELETE /restAPI/group_member*"] = "member busy"
	_, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e == nil || e.Code != "guardium_failed" || !e.Transient || !strings.Contains(e.Message, "tamamen geri alınamadı") {
		t.Fatalf("tam geri alınamadığı açıkça bildirilmeli: %v", e)
	}
	rules, _ := env.svc.store.rules(ctx, liveRuleStatuses(), 10)
	if len(rules) != 1 || rules[0].Status != ignoreRuleRevertFailed || rules[0].LastError == "" {
		t.Fatalf("iz bırakılmalı (revert_failed): %+v", rules)
	}
	if len(env.cm.groupMembers(set.groupDesc(ignoreModeSTAPSession))) != 1 {
		t.Fatal("üye Guardium'da kaldı (kaldırılamadı)")
	}
	if u := env.cm.unsafeStates(); len(u) != 0 {
		t.Fatalf("hiçbir anda ölçütsüz/boş gruba bağlı ignore yüklenmemeli: %v", u)
	}
	// A new apply for the same bucket waits for the previous trace to be cleaned up (no nested/double write).
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()}); e == nil || e.Code != "revert_pending" || !e.Transient {
		t.Fatalf("revert_pending beklenir: %v", e)
	}
	// It is not retried before 5 minutes; when it elapses the system cleans up (Guardium has recovered).
	env.svc.expireDue(ctx)
	if r, _ := env.svc.store.rule(ctx, rules[0].ID); r.Status != ignoreRuleRevertFailed {
		t.Fatalf("erken yeniden deneme olmamalı: %+v", r)
	}
	delete(env.cm.failOn, "DELETE /restAPI/group_member*")
	if _, err := env.pg.Exec(`UPDATE guardium_ignore_rules SET attempt_at = NOW() - interval '6 minutes' WHERE id = $1`, rules[0].ID); err != nil {
		t.Fatal(err)
	}
	env.svc.expireDue(ctx)
	if r, _ := env.svc.store.rule(ctx, rules[0].ID); r.Status != ignoreRuleReverted {
		t.Fatalf("temizlenip reverted olmalı: %+v", r)
	}
	if len(env.cm.groupMembers(set.groupDesc(ignoreModeSTAPSession))) != 0 {
		t.Fatal("üye kaldırılmış olmalı")
	}
	// After cleanup the same suggestion can be applied now.
	delete(env.cm.failOn, "POST /restAPI/rule_action*")
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()}); e != nil {
		t.Fatalf("temizlik sonrası uygulanmalı: %v", e)
	}
}

func TestIgnoreApplyIsIdempotentWhenAnActiveIgnoreAlreadyExists(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	tp := IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"}
	first, e := env.svc.Apply(ctx, manualFor(t, env, tp).ID, IgnoreApplyRequest{Actor: adminActor()})
	if e != nil {
		t.Fatal(e)
	}
	// As if a previous apply wrote to Guardium and was interrupted before it could record the suggestion state: a new pending suggestion for the same bucket -> bound to the existing active ignore.
	p2 := manualFor(t, env, tp)
	callsBefore := len(env.cm.calls)
	res, e := env.svc.Apply(ctx, p2.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e != nil {
		t.Fatalf("idempotent olmalı: %v", e)
	}
	if res.Rule.ID != first.Rule.ID || len(res.Log) == 0 || !strings.Contains(res.Log[0], "zaten etkin") {
		t.Fatalf("mevcut ignore'a bağlanmalı: %+v", res)
	}
	// The policy level can be read (GET); there must be no write.
	for _, c := range env.cm.calls[callsBefore:] {
		if !strings.HasPrefix(c, "GET ") {
			t.Fatalf("Guardium'a yeniden yazılmamalı: %v", env.cm.calls[callsBefore:])
		}
	}
	if pr, _ := env.svc.store.proposal(ctx, p2.ID); pr.Status != ignoreStatusApplied || pr.RuleID == nil || *pr.RuleID != first.Rule.ID {
		t.Fatalf("öneri mevcut kayda bağlı uygulanmış olmalı: %+v", pr)
	}
}

// ---- manual suggestion and review gates ----

func TestIgnoreManualProposalsGoThroughTheSameGatesAsTheDetector(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	seedTupleWorld(t, env) // BATCH2: produced a policy violation in recent hours
	ctx := context.Background()
	review := func(tp IgnoreTuple) []string {
		t.Helper()
		p, e := env.svc.CreateManual(ctx, tp, "", adminActor())
		if e != nil {
			t.Fatalf("%s: %v", tp.display(), e)
		}
		return p.ReviewReasons
	}
	if r := review(tupleViolating); !containsStr(r, "policy_violations") {
		t.Fatalf("ihlal üreten demet elle önerilse de inceleme gerektirmeli: %v", r)
	}
	if r := review(tupleProtected); !containsStr(r, "protected_user") {
		t.Fatalf("korumalı kullanıcı: %v", r)
	}
	if r := review(IgnoreTuple{DBUser: "APP9", ClientIP: "10.9.9.1"}); !containsStr(r, "incomplete_tuple") {
		t.Fatalf("kaynak programı olmayan demet incelemeli olmalı: %v", r)
	}
	if r := review(tupleNoisy); len(r) != 0 {
		t.Fatalf("temiz demet inceleme gerektirmemeli: %v", r)
	}
	// A manually suggested bucket that needs review cannot be ignored from the mail: no link is produced, in the UI it asks for explicit approval.
	p, _ := env.svc.CreateManual(ctx, tupleViolating, "", adminActor())
	if !p.ReviewReq {
		t.Fatalf("ReviewReq: %+v", p)
	}
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()}); e == nil || e.Code != "ack_required" {
		t.Fatalf("açık onay istenmeli: %v", e)
	}
	// Audited: a rejected apply attempt is recorded.
	if evs := auditEventsOf(t, env.audit, "guardium_ignore_apply_denied"); len(evs) != 1 || evs[0].Outcome != "failure" || fmt.Sprint(evs[0].Details["code"]) != "ack_required" {
		t.Fatalf("reddedilen uygulama denetlenmeli: %+v", evs)
	}
	// Values containing invisible/control characters can never become a suggestion by any path.
	for _, bad := range []string{"APP\u200b", "A\u202eB", "A\x00B", "A\nB"} {
		if _, e := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: bad, SourceProgram: "java", ClientIP: "10.9.9.1"}, "", adminActor()); e == nil || e.Code != "tuple_not_allowed" {
			t.Errorf("%q reddedilmeli: %v", bad, e)
		}
	}
	// When applied with Approve the audit record carries the approval and the reasons.
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Ack: true, Note: "sorumlu onayladı", Actor: adminActor()}); e != nil {
		t.Fatal(e)
	}
	evs := auditEventsOf(t, env.audit, "guardium_ignore_applied")
	if len(evs) != 1 || fmt.Sprint(evs[0].Details["acknowledged_review"]) != "true" || !strings.Contains(fmt.Sprint(evs[0].Details["review_reasons"]), "policy_violations") {
		t.Fatalf("uygulama kaydı onayı ve nedenleri taşımalı: %+v", evs)
	}
}

func TestIgnoreApplyFromMailIsRefusedForReviewProposalsEvenWithAcknowledgement(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	// Defence in depth: the mail channel cannot give explicit approval; even if the token/preview layer is bypassed, Apply does not apply a suggestion needing review from the mail.
	env := newIgnoreEnv(t)
	ctx := context.Background()
	prot := manualFor(t, env, tupleProtected)
	mailActor := ignoreActor{Name: "mail-bağlantısı:x", Role: "mail_link", Via: ignoreViaMail}
	_, e := env.svc.Apply(ctx, prot.ID, IgnoreApplyRequest{Ack: true, Actor: mailActor})
	if e == nil || e.Code != "review_required" || e.Status != http.StatusForbidden {
		t.Fatalf("posta kanalı incelemeli öneriyi uygulayamamalı: %v", e)
	}
	if env.cm.callCount("POST") != 0 {
		t.Fatalf("Guardium'a yazılmamalı: %v", env.cm.calls)
	}
	if evs := auditEventsOf(t, env.audit, "guardium_ignore_apply_denied"); len(evs) != 1 || evs[0].AuthMethod != "mail_link" {
		t.Fatalf("reddedilen posta girişimi denetlenmeli: %+v", evs)
	}
}

// ---- public endpoints ----

func jsonKeys(v any, into map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			into[k] = true
			jsonKeys(val, into)
		}
	case []any:
		for _, val := range x {
			jsonKeys(val, into)
		}
	}
}

// ---- ayarlar ----

// ---- detector ----

func TestIgnoreDetectorExcludedTuplesDoNotConsumeTheCandidateCap(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	seedTupleWorld(t, env)
	ctx := context.Background()
	p := ignoreDetectParamsOf(ignoreDetectParamsSmall)
	// Limit 1: even if the two highest-volume buckets are deferred/ignored the remaining excessive bucket must be found (the exclusion is applied BEFORE the limit).
	det, err := env.svc.detectTuples(ctx, p, false, 1, nil)
	if err != nil || len(det.Items) != 1 || !det.Truncated {
		t.Fatalf("dışlamasız: bir demet ve kırpıldı bilgisi: %+v %v", det, err)
	}
	exclude := map[string]bool{tupleProtected.key(): true, tupleViolating.key(): true}
	det, err = env.svc.detectTuples(ctx, p, false, 1, exclude)
	if err != nil || len(det.Items) != 1 || det.Items[0].IgnoreTuple.key() != tupleNoisy.key() || det.Truncated {
		t.Fatalf("dışlananlar sınıra sayılmamalı, kalan aşırı demet bulunmalı: %+v %v", det, err)
	}
}

func TestIgnoreDetectorUsesSQLConditionsSoStableHeavyTuplesCannotCrowdOutANewExcessiveOne(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	// 25 stable busy buckets (the same volume every day; in the last hours a VOLUME HIGHER THAN THE NEW BUCKET) + 1 new excessive bucket: a detector that takes the first N rows by volume and filters in Go
	// (limit 3*6+3 = 21 rows) would miss the new bucket; when the conditions are applied in SQL only the truly excessive row comes back.
	for i := 0; i < 25; i++ {
		tp := IgnoreTuple{DBUser: fmt.Sprintf("STABLE%02d", i), SourceProgram: "etl", ClientIP: fmt.Sprintf("10.20.0.%d", i+1)}
		for d := 2; d <= 3; d++ {
			tupleRows(t, env.conn, tp, now.AddDate(0, 0, -d).Truncate(time.Hour), 2000, "", "", "")
		}
		tupleRows(t, env.conn, tp, now.Add(-40*time.Minute), 4000, "", "", "")
	}
	newcomer := IgnoreTuple{DBUser: "NEWCOMER", SourceProgram: "java", ClientIP: "10.30.0.1"}
	tupleRows(t, env.conn, newcomer, now.Add(-40*time.Minute), 2600, "", "", "")
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"window_hours": []any{float64(3)}, "baseline_days": float64(7), "min_events_per_hour": float64(500), "ratio": float64(5), "peak_factor": float64(2),
		"min_share_percent": float64(0), "max_candidates": float64(3)}
	p := ignoreDetectParamsOf(params)
	// The page is shrunk (at most 2 x 5 = 10 rows read): if the excess conditions were not in SQL the new bucket (26th by volume) could never be read.
	oldSize, oldPages := detectPageSize, detectMaxPages
	detectPageSize, detectMaxPages = 5, 2
	det, err := env.svc.detectTuples(ctx, p, false, 3, nil)
	detectPageSize, detectMaxPages = oldSize, oldPages
	if err != nil {
		t.Fatal(err)
	}
	if len(det.Items) != 1 || det.Items[0].IgnoreTuple.key() != newcomer.key() || det.Truncated {
		t.Fatalf("yalnız yeni aşırı demet bulunmalı (kararlı yoğun demetler sınırı doldurmamalı): %+v", det.Items)
	}
	// Dry-run mode (all) lists the same buckets together with the reasons: the stable ones are "not excessive".
	all, err := env.svc.detectTuples(ctx, p, true, 30, nil)
	if err != nil {
		t.Fatal(err)
	}
	excessive := 0
	for _, a := range all.Items {
		if a.Excessive {
			excessive++
		}
	}
	if excessive != 1 || len(all.Items) < 26 {
		t.Fatalf("kuru çalıştırmada 26 demet listelenmeli, yalnız biri aşırı: %d / %d", excessive, len(all.Items))
	}
}

func TestIgnoreEvaluateKeepsOpenProposalsWhenTheSummaryHasNoFreshData(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	seedTupleWorld(t, env)
	rule, _ := env.eng.GetRule(ctx, "guardium-excessive-activity")
	if res, err := env.svc.evaluate(ctx, evalContext{Rule: rule}); err != nil || len(res.Matches) != 3 {
		t.Fatalf("başlangıç: %d %v", len(res.Matches), err)
	}
	pending := func() int {
		var n int
		_ = env.pg.QueryRow(`SELECT count(*) FROM guardium_ignore_proposals WHERE status = 'pending'`).Scan(&n)
		return n
	}
	if pending() != 3 {
		t.Fatalf("3 bekleyen öneri: %d", pending())
	}
	clearCache := func() {
		env.svc.mu.Lock()
		env.svc.cache = map[string]ignoreDetectCache{}
		env.svc.mu.Unlock()
	}
	// The summary was emptied / stalled: the result "no excessive bucket" cannot be drawn, the pending suggestions are NOT CLOSED.
	if err := env.conn.Exec(ctx, `TRUNCATE TABLE dash_tuple_hourly`); err != nil {
		t.Fatal(err)
	}
	clearCache()
	res, err := env.svc.evaluate(ctx, evalContext{Rule: rule})
	if err != nil || len(res.Matches) != 0 {
		t.Fatalf("veri yokken eşleşme olmamalı: %d %v", len(res.Matches), err)
	}
	if pending() != 3 {
		t.Fatalf("özette veri yokken bekleyen öneriler kapatılmamalı: %d", pending())
	}
	// The summary is rebuilt (no cursor -> from the start): the data is current and was seen. If the thresholds are raised so that no bucket can pass, suggestions that are no longer excessive are closed.
	if err := env.conn.Exec(ctx, `TRUNCATE TABLE dash_tuple_wm`); err != nil {
		t.Fatal(err)
	}
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	strict := rule
	strict.Params = map[string]any{}
	for k, v := range rule.Params {
		strict.Params[k] = v
	}
	strict.Params["min_events_per_hour"] = float64(1e9)
	clearCache()
	if res, err := env.svc.evaluate(ctx, evalContext{Rule: strict}); err != nil || len(res.Matches) != 0 {
		t.Fatalf("aşırı demet kalmamalı: %d %v", len(res.Matches), err)
	}
	if pending() != 0 {
		t.Fatalf("veri güncel ve görülmüşken artık aşırı olmayan öneriler kapanmalı: %d", pending())
	}
}

func TestIgnoreEvaluateClosesOnlyItsOwnRulesProposals(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	seedTupleWorld(t, env)
	// Pending suggestions of another rule / opened manually must not be closed even if this detector says "no excessive bucket".
	foreign := IgnoreTuple{DBUser: "OTHERRULE", SourceProgram: "java", ClientIP: "10.77.0.1"}
	manual := IgnoreTuple{DBUser: "MANUALONE", SourceProgram: "java", ClientIP: "10.77.0.2"}
	fid, _, _ := env.svc.store.upsertProposal(ctx, IgnoreProposal{Fingerprint: "f", Tuple: foreign, TupleKey: foreign.key(), Mode: ignoreModeSTAPSession, Source: "detector", DetectorRule: "baska-kural"})
	mid, _, _ := env.svc.store.upsertProposal(ctx, IgnoreProposal{Fingerprint: "m", Tuple: manual, TupleKey: manual.key(), Mode: ignoreModeSTAPSession, Source: "manual"})
	rule, _ := env.eng.GetRule(ctx, "guardium-excessive-activity")
	if _, err := env.svc.evaluate(ctx, evalContext{Rule: rule}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{fid, mid} {
		if p, _ := env.svc.store.proposal(ctx, id); p.Status != ignoreStatusPending {
			t.Fatalf("%s kapatılmamalı: %+v", p.Tuple.DBUser, p)
		}
	}
}

// ---- second independent review fixes ----

func countStr(list []string, v string) int {
	n := 0
	for _, x := range list {
		if x == v {
			n++
		}
	}
	return n
}

func TestIgnoreApplyRepushesTheCleanPolicyWhenAReinstallCallTimedOut(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	set := defaultIgnoreSettings()
	p := manualFor(t, env, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"})
	// A single appliance: the reinstall call times out but Guardium COMPLETES the install (the response was lost). The old code would not reinstall to "an appliance that did not report success":
	// the rule/member is deleted from the saved policy but the collector keeps running the policy with the ignore.
	env.cm.ambiguousReinstall["collector1.example"] = 1
	_, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e == nil || e.Code != "guardium_failed" {
		t.Fatalf("zaman aşımı hatası bildirilmeli: %v", e)
	}
	if n := countStr(env.cm.reinstalled, "Policy A|collector1.example"); n != 2 {
		t.Fatalf("temiz politika belirsiz cihaza yeniden basılmalı (ignore'lu + temiz = 2 yükleme): %d %v", n, env.cm.reinstalled)
	}
	if len(env.cm.groupMembers(set.groupDesc(ignoreModeSTAPSession))) != 0 || env.cm.rule("Policy A", set.ruleDesc(ignoreModeSTAPSession)) != nil {
		t.Fatalf("Guardium eski haline dönmeli: %v", env.cm.ruleNames("Policy A"))
	}
	if failed, _ := env.svc.store.rules(ctx, []string{ignoreRuleFailed}, 5); len(failed) != 1 {
		t.Fatalf("temiz geri sarma failed kaydı bırakır: %+v", failed)
	}
	if u := env.cm.unsafeStates(); len(u) != 0 {
		t.Fatalf("güvensiz durum: %v", u)
	}
}

func TestIgnoreApplyWhoseRollbackRepushAlsoTimesOutLeavesATraceThatIsRetriedUntilClean(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	set := defaultIgnoreSettings()
	p := manualFor(t, env, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"})
	env.cm.ambiguousReinstall["collector1.example"] = 2 // the forward load and the rewind load see a timeout
	_, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e == nil || !strings.Contains(e.Message, "tamamen geri alınamadı") {
		t.Fatalf("tam geri alınamadığı bildirilmeli: %v", e)
	}
	rules, _ := env.svc.store.rules(ctx, liveRuleStatuses(), 5)
	if len(rules) != 1 || rules[0].Status != ignoreRuleRevertFailed {
		t.Fatalf("iz (revert_failed) bırakılmalı: %+v", rules)
	}
	// The third load (the system's retry) succeeds: the record is cleaned up and becomes reverted.
	if _, err := env.pg.Exec(`UPDATE guardium_ignore_rules SET attempt_at = NOW() - interval '6 minutes' WHERE id = $1`, rules[0].ID); err != nil {
		t.Fatal(err)
	}
	env.svc.expireDue(ctx)
	if r, _ := env.svc.store.rule(ctx, rules[0].ID); r.Status != ignoreRuleReverted {
		t.Fatalf("yeniden denemede reverted olmalı: %+v", r)
	}
	if n := countStr(env.cm.reinstalled, "Policy A|collector1.example"); n != 3 {
		t.Fatalf("üç yükleme beklenirdi (ignore'lu, başarısız geri sarma, başarılı deneme): %d", n)
	}
	if len(env.cm.groupMembers(set.groupDesc(ignoreModeSTAPSession))) != 0 {
		t.Fatal("üye kalmamalı")
	}
}

func TestIgnoreAmbiguousMemberWriteIsTracedWhenAbsentAndCleanedWhenPresent(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	set := defaultIgnoreSettings()
	// (1) The write call timed out and was NOT done in Guardium: clean now but the operation could complete later -> a trace is left, the system looks again.
	p := manualFor(t, env, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"})
	env.cm.ambiguousAdd, env.cm.addApplied = 1, false
	_, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e == nil || !strings.Contains(e.Message, "tamamen geri alınamadı") || !strings.Contains(e.Message, "belirsiz") {
		t.Fatalf("belirsiz yazım iz bırakmalı ve bildirilmeli: %v", e)
	}
	rules, _ := env.svc.store.rules(ctx, liveRuleStatuses(), 5)
	if len(rules) != 1 || rules[0].Status != ignoreRuleRevertFailed {
		t.Fatalf("revert_failed izi beklenirdi: %+v", rules)
	}
	if _, err := env.pg.Exec(`UPDATE guardium_ignore_rules SET attempt_at = NOW() - interval '6 minutes' WHERE id = $1`, rules[0].ID); err != nil {
		t.Fatal(err)
	}
	env.svc.expireDue(ctx)
	if r, _ := env.svc.store.rule(ctx, rules[0].ID); r.Status != ignoreRuleReverted {
		t.Fatalf("sistemin bakışında (üye yok) temizlenip reverted olmalı: %+v", r)
	}
	// (2) The write call timed out but Guardium COMPLETED it (the member exists): the state is known, the rewind removes it and finishes clean.
	q := manualFor(t, env, IgnoreTuple{DBUser: "APP2", SourceProgram: "java", ClientIP: "10.5.5.2"})
	env.cm.ambiguousAdd, env.cm.addApplied = 1, true
	if _, e := env.svc.Apply(ctx, q.ID, IgnoreApplyRequest{Actor: adminActor()}); e == nil || strings.Contains(e.Message, "tamamen geri alınamadı") {
		t.Fatalf("üye görünüyorsa geri sarma temiz bitmeli: %v", e)
	}
	if len(env.cm.groupMembers(set.groupDesc(ignoreModeSTAPSession))) != 0 {
		t.Fatal("yazılmış görünen üye geri alınmalı")
	}
}

func TestIgnoreRevertMarksItselfRetriableBeforeTouchingGuardiumAndRestoresOnLockConflict(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	res, e := env.svc.Apply(ctx, manualFor(t, env, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"}).ID, IgnoreApplyRequest{Actor: adminActor()})
	if e != nil {
		t.Fatal(e)
	}
	id := res.Rule.ID
	// On the FIRST touch of Guardium the record must be "reverting" (revert_failed + marker): even if the process dies the background round completes it.
	var seen IgnoreRule
	seenSet := false
	env.cm.hook = func(method, endpoint string) {
		if !seenSet && method == http.MethodGet && strings.HasPrefix(endpoint, "/restAPI/group") {
			seen, _ = env.svc.store.rule(context.Background(), id)
			seenSet = true
		}
	}
	if _, e := env.svc.Revert(ctx, id, adminActor(), ""); e != nil {
		t.Fatal(e)
	}
	env.cm.hook = nil
	if !seenSet || seen.Status != ignoreRuleRevertFailed || !seen.Reverting || seen.LastError != ignoreRevertingNote {
		t.Fatalf("Guardium'a dokunmadan önce işaret konmalı: %+v", seen)
	}
	if r, _ := env.svc.store.rule(ctx, id); r.Status != ignoreRuleReverted || r.Reverting || r.LastError != "" {
		t.Fatalf("sonunda reverted ve işaretsiz olmalı: %+v", r)
	}
	// If nothing was written because of the lock, ONLY the marker this call set is removed (the record returns to active).
	res2, e := env.svc.Apply(ctx, manualFor(t, env, IgnoreTuple{DBUser: "APP2", SourceProgram: "java", ClientIP: "10.5.5.2"}).ID, IgnoreApplyRequest{Actor: adminActor()})
	if e != nil {
		t.Fatal(e)
	}
	if _, err := env.gm.GetSyncEngine().LeaseMgr.Acquire(guardiumsync.TargetTypePolicy, "Policy A", "baska-islem", 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, e := env.svc.Revert(ctx, res2.Rule.ID, adminActor(), ""); e == nil || e.Code != "policy_locked" {
		t.Fatalf("kilitliyken policy_locked: %v", e)
	}
	if r, _ := env.svc.store.rule(ctx, res2.Rule.ID); r.Status != ignoreRuleActive || r.LastError != "" || r.Reverting {
		t.Fatalf("işaret kaldırılıp kayıt etkin dönmeli: %+v", r)
	}
	// Store semantics: the second beginRevert is rejected; abortRevert returns only the marked record to active (it does not erase another operation's real error).
	ok1, _ := env.svc.store.beginRevert(ctx, res2.Rule.ID)
	ok2, _ := env.svc.store.beginRevert(ctx, res2.Rule.ID)
	if !ok1 || ok2 {
		t.Fatalf("beginRevert yalnız bir kez başarılı olmalı: %v %v", ok1, ok2)
	}
	if _, err := env.pg.Exec(`UPDATE guardium_ignore_rules SET last_error = 'gerçek hata' WHERE id = $1`, res2.Rule.ID); err != nil {
		t.Fatal(err)
	}
	_ = env.svc.store.abortRevert(ctx, res2.Rule.ID)
	if r, _ := env.svc.store.rule(ctx, res2.Rule.ID); r.Status != ignoreRuleRevertFailed || r.LastError != "gerçek hata" {
		t.Fatalf("işareti taşımayan kayıt etkine döndürülmemeli: %+v", r)
	}
}

func TestIgnoreApplyRecomputesTheSignalsAtApplyTime(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	seedTupleWorld(t, env)
	p := manualFor(t, env, tupleNoisy)
	if p.ReviewReq {
		t.Fatalf("düzenek: öneri açılırken temiz olmalı: %+v", p)
	}
	// After the suggestion was opened the bucket produced a policy violation: Apply recomputes the flags; it cannot be applied from the mail, in the UI it asks for explicit approval.
	// The new rows' received_at must be AFTER the summary cursor (in the real flow rows are written now): "21 s ago" by the ClickHouse clock (20 s safety margin).
	time.Sleep(2 * time.Second)
	if err := env.conn.Exec(ctx, `INSERT INTO global_db_activity_logs
		(log_id, received_at, sql_timestamp, request_type, db_user, client_ip, source_program, server_ip, service_name, source, event_count, sql_query, severity, succeeded)
		SELECT generateUUIDv4(), now64(3) - toIntervalSecond(21), now64(3) - toIntervalMinute(10) + toIntervalMillisecond(number), 'POLICY_VIOLATION', ?, ?, ?, ?, ?, 'live:192.0.2.8', 1, 'select 1', '2', ''
		FROM numbers(30)`, tupleNoisy.DBUser, tupleNoisy.ClientIP, tupleNoisy.SourceProgram, tupleNoisy.ServerIP, tupleNoisy.ServiceName); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	_, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()})
	if e == nil || e.Code != "ack_required" || !strings.Contains(e.Message, "politika ihlali") {
		t.Fatalf("yeni ihlal açık onay istemeli: %v", e)
	}
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: ignoreActor{Name: "mail-bağlantısı:x", Via: ignoreViaMail}, Ack: true}); e == nil || e.Code != "review_required" {
		t.Fatalf("posta kanalı yeni ihlalli öneriyi uygulayamamalı: %v", e)
	}
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Ack: true, Actor: adminActor()}); e != nil {
		t.Fatalf("onayla uygulanmalı: %v", e)
	}
}

func TestIgnoreSignalsAreUnavailableWhenTheSummaryLagsAndThatMeansReview(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	seedTupleWorld(t, env)
	if err := env.conn.Exec(ctx, `INSERT INTO dash_tuple_wm (k, watermark, updated) VALUES (1, ?, now64(3))`, time.Now().Add(-3*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	p := manualFor(t, env, tupleNoisy)
	if !p.ReviewReq || !containsStr(p.ReviewReasons, "signals_unavailable") {
		t.Fatalf("özet geride: bilinmeyen durum temiz sayılmamalı: %+v", p)
	}
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: adminActor()}); e == nil || e.Code != "ack_required" {
		t.Fatalf("açık onay istenmeli: %v", e)
	}
	// If the summary has never been built (no cursor row) the table is also empty: the signal is treated as none, no review is requested.
	if err := env.conn.Exec(ctx, `TRUNCATE TABLE dash_tuple_wm`); err != nil {
		t.Fatal(err)
	}
	q := manualFor(t, env, IgnoreTuple{DBUser: "OTHER1", SourceProgram: "java", ClientIP: "10.8.0.1"})
	if q.ReviewReq {
		t.Fatalf("özet kurulmamışken (imleç yok) inceleme istenmemeli: %+v", q)
	}
}

func TestIgnoreSignalsCoverTheWildcardScopeOfATupleWithABlankServer(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	base := IgnoreTuple{DBUser: "WILD", SourceProgram: "java", ClientIP: "10.60.0.1"} // server IP and service empty -> wildcard (%) in the member
	other := base
	other.ServerIP = "10.60.9.9"
	tupleRows(t, env.conn, base, now.Add(-30*time.Minute), 100, "", "", "")
	tupleRows(t, env.conn, other, now.Add(-20*time.Minute), 20, "POLICY_VIOLATION", "2", "")
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	set, _ := env.svc.store.settings(ctx)
	reasons, _, ok := env.svc.signalReasons(ctx, set, base)
	if !ok || !containsStr(reasons, "policy_violations") {
		t.Fatalf("joker kapsam başka sunucudaki ihlali de kapsamalı: %v ok=%v", reasons, ok)
	}
	exact := base
	exact.ServerIP = "10.60.0.5"
	if reasons, _, ok := env.svc.signalReasons(ctx, set, exact); !ok || containsStr(reasons, "policy_violations") {
		t.Fatalf("tam demet başka sunucunun ihlalini görmemeli: %v ok=%v", reasons, ok)
	}
}

func TestIgnoreTupleCatchUpDoesNotTruncateWhenTheWatermarkCannotBeRead(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	tupleRows(t, env.conn, tupleNoisy, time.Now().UTC().Add(-time.Hour), 300, "", "", "")
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	before := tupleEvents(t, env, "APP_BATCH")
	if before != 300 {
		t.Fatalf("düzenek: 300 satır özetlenmiş olmalı: %d", before)
	}
	// The cursor cannot be read (no table): this is NOT "not started yet"; the table must not be emptied and refilled from scratch.
	if err := env.conn.Exec(ctx, `DROP TABLE dash_tuple_wm`); err != nil {
		t.Fatal(err)
	}
	env.gm.tupleCatchUpRound(ctx, nil)
	if after := tupleEvents(t, env, "APP_BATCH"); after != before {
		t.Fatalf("imleç okunamıyorsa özet bozulmamalı: önce %d sonra %d", before, after)
	}
}

func TestIgnoreDetectorReportsTruncationWhenThePageCapIsReached(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	seedTupleWorld(t, env)
	p := ignoreDetectParamsOf(ignoreDetectParamsSmall)
	oldSize, oldPages := detectPageSize, detectMaxPages
	detectPageSize, detectMaxPages = 1, 2 // at most 2 rows are read; there are 3 eligible buckets
	det, err := env.svc.detectTuples(context.Background(), p, false, 10, nil)
	detectPageSize, detectMaxPages = oldSize, oldPages
	if err != nil {
		t.Fatal(err)
	}
	if !det.Truncated || len(det.Items) != 2 {
		t.Fatalf("sayfa sınırında kırpıldı bilgisi verilmeli (kapatma yapılmamalı): %+v", det)
	}
}

// 2.0.125 lab test: the e-mail action resolver silently dropped an action that carries its own link ("Open report" in a report alarm).
func TestResolveActionsKeepsActionsThatCarryTheirOwnLink(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	smtp := channelRuntime{NotifyChannel: NotifyChannel{ID: "c1", Type: ChanSMTP}}
	n := notify.Notification{Kind: "alert", Actions: []notify.Action{
		{Kind: "open_report", Label: "Raporu aç", LabelEN: "Open report", URL: "https://pub.example/reports?x=1"},
		{Kind: "open_report", Label: "bağlantısız"},
	}}
	env.svc.resolveActions(ctx, smtp, 1, &n)
	if len(n.Actions) != 1 || n.Actions[0].URL != "https://pub.example/reports?x=1" {
		t.Fatalf("bağlantılı open_report korunmalı, bağlantısız düşmeli: %+v", n.Actions)
	}
}

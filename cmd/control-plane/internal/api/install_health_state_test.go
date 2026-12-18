// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.140 item 8: a per-node alert for a node whose installation directory is missing; TR + EN text, recommended action; resolves when it returns.
func TestInstallDirRuleRaisesPerNodeAndResolves(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	gm := NewGuardiumManager(nil)
	gm.SetDB(db)
	now := time.Now().UTC()
	eval := func(at time.Time) []Match {
		er, err := evalHealthInstallDir(ctx, &AlertEngine{assurance: &Assurance{GM: gm}}, evalContext{Now: at})
		if err != nil {
			t.Fatal(err)
		}
		if !er.Stateful {
			t.Fatal("a state rule: an alert resolves when the paths are back")
		}
		return er.Matches
	}
	if m := eval(now); len(m) != 0 {
		t.Fatalf("nothing reported yet: %v", m)
	}
	writeInstallHealthState(ctx, db, installHealthState{Node: "node-1", At: now, Dir: "/opt/qubesight"})
	writeInstallHealthState(ctx, db, installHealthState{Node: "node-2", At: now, Dir: "/opt/qubesight", Missing: []string{".env", "docker-compose.yml", "pipeline/vector"}})
	m := eval(now)
	if len(m) != 1 || m[0].Fingerprint != "install_dir|node-2" || m[0].Severity != "high" {
		t.Fatalf("exactly the damaged node alarms: %+v", m)
	}
	for _, want := range []string{"node-2", "/opt/qubesight", ".env", "Yapılacak"} {
		if !strings.Contains(m[0].Summary+m[0].Title, want) {
			t.Errorf("Turkish text lacks %q: %s", want, m[0].Summary)
		}
	}
	for _, want := range []string{"node-2", "/opt/qubesight", ".env", "What to do", "will NOT be able"} {
		if !strings.Contains(m[0].SummaryEN+m[0].TitleEN, want) {
			t.Errorf("English text lacks %q: %s", want, m[0].SummaryEN)
		}
	}
	// a stale report (the updater stopped reporting) never alarms by itself
	if m := eval(now.Add(installHealthFresh + time.Minute)); len(m) != 0 {
		t.Fatalf("stale state must not alarm: %v", m)
	}
	// the paths come back: the next report is clean and the alarm clears
	writeInstallHealthState(ctx, db, installHealthState{Node: "node-2", At: now.Add(time.Minute), Dir: "/opt/qubesight"})
	if m := eval(now.Add(time.Minute)); len(m) != 0 {
		t.Fatalf("resolved: %v", m)
	}
	// the rule exists as a built-in (Community feature: no capability gate in the catalog)
	found := false
	for _, r := range builtinRules() {
		if r.Kind == "health_install_dir" {
			found = true
		}
	}
	if !found {
		t.Fatal("health-install-dir must be a built-in rule")
	}
	if _, ok := healthKinds()["health_install_dir"]; !ok {
		t.Fatal("the evaluator must be registered")
	}
}

// 2.0.140 lab5 B1: a cluster member that never reported has its own visible, non-alarming state; a member that reported and went silent alarms;
// a node that is not (or no longer) a member never does.
func TestInstallDirRuleSaysNoReportFromNodeAndAlarmsWhenItStops(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	gm := NewGuardiumManager(nil)
	gm.SetDB(db)
	old := installHealthExpected
	t.Cleanup(func() { installHealthExpected = old })
	members := []string{"node-1", "node-2"}
	installHealthExpected = func(context.Context, *sql.DB) []string { return members }
	now := time.Now().UTC()
	eval := func(at time.Time) []Match {
		er, err := evalHealthInstallDir(ctx, &AlertEngine{assurance: &Assurance{GM: gm}}, evalContext{Now: at})
		if err != nil || !er.Stateful {
			t.Fatalf("%v stateful=%v", err, er.Stateful)
		}
		return er.Matches
	}
	byFP := func(ms []Match) map[string]Match {
		out := map[string]Match{}
		for _, m := range ms {
			out[m.Fingerprint] = m
		}
		return out
	}

	// nobody reported yet: both members get the information state, nothing alarms, nothing is sent
	m := byFP(eval(now))
	for _, n := range members {
		x, ok := m["install_dir_noreport|"+n]
		if !ok || x.Severity != "info" || !x.Silent {
			t.Fatalf("%s: a member without a report needs a silent info state: %+v", n, m)
		}
		if !strings.Contains(x.Title, n) || !strings.Contains(x.TitleEN, n) || textLooksTurkish(x.SummaryEN) || textLooksTurkish(x.TitleEN) {
			t.Errorf("%s: both languages, English without Turkish: %q / %q", n, x.TitleEN, x.SummaryEN)
		}
	}
	// node-1 reports: only node-2 stays in the information state
	writeInstallHealthState(ctx, db, installHealthState{Node: "node-1", At: now, Dir: "/opt/qubesight"})
	if m := byFP(eval(now)); len(m) != 1 || m["install_dir_noreport|node-2"].Fingerprint == "" {
		t.Fatalf("node-2 only: %v", m)
	}
	// node-2 reports through the cluster, clean: nothing left
	writeInstallHealthState(ctx, db, installHealthState{Node: "node-2", At: now, Dir: "/opt/qubesight-node", Via: "cluster"})
	if m := eval(now); len(m) != 0 {
		t.Fatalf("both fresh and clean: %v", m)
	}
	// node-2 stops reporting (reported before): a real alarm, not silent, in both languages; node-1 keeps reporting
	later := now.Add(installHealthFresh + 2*time.Minute)
	writeInstallHealthState(ctx, db, installHealthState{Node: "node-1", At: later, Dir: "/opt/qubesight"})
	m = byFP(eval(later))
	x, ok := m["install_dir_silent|node-2"]
	if !ok || len(m) != 1 || x.Severity != "medium" || x.Silent {
		t.Fatalf("a member that reported before and went silent must alarm: %+v", m)
	}
	if textLooksTurkish(x.SummaryEN) || textLooksTurkish(x.TitleEN) || !strings.Contains(x.SummaryEN, "node-2") {
		t.Errorf("English text: %q %q", x.TitleEN, x.SummaryEN)
	}
	// it reports again: resolved
	writeInstallHealthState(ctx, db, installHealthState{Node: "node-2", At: later, Dir: "/opt/qubesight-node", Via: "cluster"})
	if m := eval(later); len(m) != 0 {
		t.Fatalf("resolved: %v", m)
	}
	// a node that left the cluster (old record, no longer a member) never alarms
	members = []string{"node-1"}
	if m := eval(later.Add(time.Hour)); len(m) != 1 || m[0].Fingerprint != "install_dir_silent|node-1" {
		t.Fatalf("only the member that stopped alarms, the departed node does not: %+v", m)
	}
}

// A silent state is shown in the alert list but sends nothing (no notification, no new-alert hook, no resolve message).
func TestSilentMatchIsStoredButNeverAnnounced(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	gm := NewGuardiumManager(nil)
	gm.SetDB(db)
	hooked := 0
	e := &AlertEngine{gm: gm, assurance: &Assurance{GM: gm}, onNewAlert: func(context.Context, AlertRule, Alert) { hooked++ }}
	rule := AlertRule{ID: "health-install-dir", Name: "Kurulum dizini eksik", Category: AlertCatPlatform, Kind: "health_install_dir", Severity: "high"}
	_, _ = db.ExecContext(ctx, `INSERT INTO alert_rules (id, name, description, category, kind, params, severity, enabled, built_in, channels) VALUES ($1,$2,'',$3,$4,'{}',$5,TRUE,TRUE,'[]') ON CONFLICT DO NOTHING`,
		rule.ID, rule.Name, rule.Category, rule.Kind, rule.Severity)
	a, inserted, err := e.raise(ctx, rule, Match{Fingerprint: "install_dir_noreport|n", Severity: "info", Silent: true, Title: "t", Summary: "s"}, false)
	if err != nil || !inserted {
		t.Fatalf("%v %v", err, inserted)
	}
	if a.Severity != "info" || !alertIsSilent(a.Evidence) {
		t.Fatalf("the stored alert is info and marked silent: %+v", a)
	}
	if hooked != 0 {
		t.Fatal("a silent state must not trigger the new-alert hook")
	}
	_, _, _ = e.raise(ctx, rule, Match{Fingerprint: "install_dir|n", Severity: "high", Title: "t2", Summary: "s2"}, false)
	if hooked != 1 {
		t.Fatalf("a normal alert still triggers the hook: %d", hooked)
	}
}

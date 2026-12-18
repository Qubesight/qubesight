// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 2.0.136 slow-query lesson: a dimension taken from ONE sampled row of a group must not decide what a search/filter/label shows.
// Same object touched on two assets: the alert must name both assets, so searching for either finds it.
func TestObjectOpAlertNamesEveryAssetOfTheGroup(t *testing.T) {
	env := newAlertEnv(t, "sensitive-delete")
	ctx := context.Background()
	env.catalogSeed(t)
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	a := liveEvent("ali", "DELETE", "customers", "DELETE FROM customers WHERE id < 100")
	b := liveEvent("veli", "DELETE", "customers", "DELETE FROM customers WHERE id > 900")
	b.serverIP = "10.0.0.2"
	insertEvents(t, env.conn, []testEvent{a, b})
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	al := env.alertsBy(t, "sensitive-delete")
	if len(al) != 1 {
		t.Fatalf("alerts: %d", len(al))
	}
	assets, _ := al[0].Evidence["assets"].([]any)
	if len(assets) != 2 || assets[0] != "10.0.0.1" || assets[1] != "10.0.0.2" {
		t.Fatalf("evidence assets: %+v", al[0].Evidence)
	}
	for _, q := range []string{"10.0.0.1", "10.0.0.2"} {
		got, _, err := env.eng.ListAlerts(ctx, AlertFilter{RuleID: "sensitive-delete", Q: q, IncludeTest: true, Limit: 10})
		if err != nil || len(got) != 1 {
			t.Fatalf("search %s: %d %v", q, len(got), err)
		}
	}
}

// Sensitive object access matrix / recent writes: the per-user asset list came from any(asset) of a group that spans assets.
func TestSensitiveAccessKeepsEveryAsset(t *testing.T) {
	svc, gm, conn, _ := sensitiveEnv(t)
	ctx := context.Background()
	base := testEvent{db: "crm", serverType: "MSSQL", user: "ali", verb: "DELETE", objects: "customers", sql: "DELETE FROM customers", eventCount: 2, tsAgo: 2 * time.Hour}
	a, b := base, base
	a.serverIP, b.serverIP = "10.0.0.1", "10.0.0.2"
	insertEvents(t, conn, []testEvent{a, b})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	_, _ = svc.Reclassify(ctx)
	mx, err := svc.ObjectAccessMatrix(ctx, "crm", "customers", 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var events int64
	for _, e := range mx {
		if e.User == "ali" && e.Op == "DELETE" {
			seen[e.Asset] = true
			events += e.Events
		}
	}
	if !seen["10.0.0.1"] || !seen["10.0.0.2"] || events != 4 {
		t.Fatalf("matrix assets=%v events=%d rows=%+v", seen, events, mx)
	}
	if !strings.Contains(sensAccessFrom, "asset") {
		t.Fatal("sensAccessFrom has no asset")
	}
}

// Source health: one address can host two products; the single sampled Engine must not be the only one a search can match.
func TestAssetHealthListsEveryEngineOfAnAddress(t *testing.T) {
	env := newAlertEnv(t, "source-silence")
	ctx := context.Background()
	var evs []testEvent
	for _, h := range []int{1, 2, 3} {
		for _, st := range []string{"MYSQL", "POSTGRESQL"} {
			evs = append(evs, testEvent{user: "u", verb: "SELECT", objects: "t", db: "d", serverType: st, serverIP: "10.7.7.7", tsAgo: time.Duration(h)*time.Hour + 5*time.Minute})
		}
	}
	insertEvents(t, env.conn, evs)
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	rep, err := env.eng.ComputeAssetHealth(ctx, map[string]any{"mode": "live"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range rep.Assets {
		if a.Asset == "10.7.7.7" {
			if strings.Join(a.Engines, ",") != "MYSQL,POSTGRESQL" {
				t.Fatalf("engines: %+v", a)
			}
			return
		}
	}
	t.Fatalf("asset missing: %+v", rep.Assets)
}

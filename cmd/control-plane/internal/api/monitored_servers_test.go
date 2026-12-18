// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"testing"
	"time"
)

// N2: RDS/Aurora servers from CloudWatch Logs (no IP/port, host name) are counted in the licence; the same server with two identities counts as one.
func TestCountMonitoredUnion(t *testing.T) {
	targets := []monitoredTarget{
		{engine: "POSTGRESQL", host: "10.0.0.5", asset: "10.0.0.5", name: "pgprod"},
		{engine: "POSTGRESQL", host: "qslab-aurora.cluster-x.eu-west-1.rds.amazonaws.com", asset: "qslab-aurora.cluster-x.eu-west-1.rds.amazonaws.com"},
	}
	active := []monitoredActive{
		{"POSTGRESQL", "10.0.0.5", ""},     // hedefte var
		{"POSTGRESQL", "pgprod", ""},       // the target's host name: the same server
		{"POSTGRESQL", "qslab-pg", ""},     // CloudWatch: yeni
		{"POSTGRESQL", "qslab-aurora", ""}, // the short name of the manually added DNS target: the same server
		{"POSTGRES", "QSLAB-PG", ""},       // the same server, upper case / engine alias
		{"MYSQL", "qslab-pg", ""},          // another engine: a separate server
	}
	if got := countMonitoredUnion(targets, active); got != 4 {
		t.Fatalf("count = %d, want 4", got)
	}
	if got := countMonitoredUnion(nil, nil); got != 0 {
		t.Fatalf("empty = %d", got)
	}
}

// F3 (2.0.112): when the same Aurora cluster comes via CloudWatch (cluster name) and DAS (instance name + cluster name) it is one database; different clusters stay separate.
func TestCountMonitoredUnionDASClusterDedup(t *testing.T) {
	cases := []struct {
		name   string
		active []monitoredActive
		want   int
	}{
		{"CloudWatch + DAS same cluster", []monitoredActive{{"POSTGRESQL", "qs-aurora", ""}, {"POSTGRESQL", "qs-aurora-1", "qs-aurora"}}, 1},
		{"DAS two instances of one cluster", []monitoredActive{{"POSTGRESQL", "qs-aurora-1", "qs-aurora"}, {"POSTGRESQL", "qs-aurora-2", "qs-aurora"}}, 1},
		{"DAS only, no CloudWatch", []monitoredActive{{"POSTGRESQL", "qs-aurora-1", "qs-aurora"}}, 1},
		{"two different clusters stay two", []monitoredActive{{"POSTGRESQL", "a-1", "a"}, {"POSTGRESQL", "b-1", "b"}, {"POSTGRESQL", "a", ""}}, 2},
		{"DAS without cluster name keeps instance", []monitoredActive{{"POSTGRESQL", "qs-aurora-1", ""}, {"POSTGRESQL", "qs-aurora", ""}}, 2},
		{"same name, other engine is another server", []monitoredActive{{"POSTGRESQL", "qs-aurora", ""}, {"MYSQL", "qs-aurora-1", "qs-aurora"}}, 2},
		{"RDS instance (cluster = instance id) equals CloudWatch asset", []monitoredActive{{"ORACLE", "db1", ""}, {"ORACLE", "db1", "db1"}}, 1},
	}
	for _, c := range cases {
		if got := countMonitoredUnion(nil, c.active); got != c.want {
			t.Errorf("%s: got %d want %d", c.name, got, c.want)
		}
	}
	// A manually added target also matches by the cluster name.
	targets := []monitoredTarget{{engine: "POSTGRESQL", host: "qs-aurora.cluster-x.eu-west-1.rds.amazonaws.com", asset: "qs-aurora.cluster-x.eu-west-1.rds.amazonaws.com"}}
	if got := countMonitoredUnion(targets, []monitoredActive{{"POSTGRESQL", "qs-aurora-1", "qs-aurora"}}); got != 1 {
		t.Errorf("target + DAS cluster: got %d want 1", got)
	}
}

// F3 cache: a full scan once, the calls in between are incremental and merge, a failed read keeps the old mapping, when the TTL expires the full scan is renewed.
func TestDASClusterCache(t *testing.T) {
	clock := time.Unix(2_000_000, 0)
	fullN, incN := 0, 0
	var since []time.Time
	incFail := false
	inc := map[string]string{}
	full := func(context.Context, time.Time) (map[string]string, error) {
		fullN++
		return map[string]string{"postgresql|a-1": "a"}, nil
	}
	sinceF := func(_ context.Context, s time.Time) (map[string]string, error) {
		incN++
		since = append(since, s)
		if incFail {
			return nil, errors.New("down")
		}
		return inc, nil
	}
	c := &dasClusterCache{now: func() time.Time { return clock }}
	ctx := context.Background()
	if c.get(ctx, 30, full, sinceF)["postgresql|a-1"] != "a" || fullN != 1 || incN != 0 {
		t.Fatalf("first: full=%d inc=%d", fullN, incN)
	}
	clock = clock.Add(10 * time.Second) // shorter than the minimum interval: no query
	c.get(ctx, 30, full, sinceF)
	if fullN != 1 || incN != 0 {
		t.Fatalf("min gap: full=%d inc=%d", fullN, incN)
	}
	clock = clock.Add(5 * time.Minute)
	inc = map[string]string{"postgresql|b-1": "b"}
	got := c.get(ctx, 30, full, sinceF)
	if got["postgresql|a-1"] != "a" || got["postgresql|b-1"] != "b" || fullN != 1 || incN != 1 {
		t.Fatalf("merge: %v full=%d inc=%d", got, fullN, incN)
	}
	if want := time.Unix(2_000_000, 0).Add(-dasClusterOverlap); !since[0].Equal(want) {
		t.Fatalf("since=%v want %v", since[0], want)
	}
	clock = clock.Add(5 * time.Minute)
	incFail = true
	prev := c.scannedAt
	if got := c.get(ctx, 30, full, sinceF); got["postgresql|b-1"] != "b" || !c.scannedAt.Equal(prev) {
		t.Fatalf("failed incremental must keep map and window: %v", got)
	}
	// different window / full scan when the TTL expires; if the full scan fails the old map stays
	clock = clock.Add(dasClusterTTL)
	failFull := func(context.Context, time.Time) (map[string]string, error) { return nil, errors.New("down") }
	if got := c.get(ctx, 30, failFull, sinceF); got["postgresql|b-1"] != "b" {
		t.Fatalf("failed full must keep old map: %v", got)
	}
	if got := c.get(ctx, 30, full, sinceF); got["postgresql|b-1"] != "" || got["postgresql|a-1"] != "a" || fullN != 2 {
		t.Fatalf("full refresh replaces: %v full=%d", got, fullN)
	}
	// if there is no mapping at all and the read fails, an empty map (old behaviour)
	c2 := &dasClusterCache{now: func() time.Time { return clock }}
	if got := c2.get(ctx, 30, failFull, sinceF); len(got) != 0 {
		t.Fatalf("fallback: %v", got)
	}
}

// H8 (2.0.112 AWS HA test): in the first events that arrive before Activity Streams' name resolution finishes, Aurora carries the "db-..." server / "cluster-..." service identifier,
// in later ones the instance name and the writer's private IP; CloudWatch sees the same cluster by the cluster name. Mix (RDS PG, Aurora, own server) = 3.
func TestH8AuroraIdentityMergesResourceIDs(t *testing.T) {
	const ls = "aws-das:cluster-ABCDEFGHIJKLMN"
	m := map[string]string{}
	dasAddRow(m, "POSTGRESQL", "db-ZXCVBNMASDFGH", "cluster-ABCDEFGHIJKLMN", ls) // first 150 events: only identifiers
	dasAddRow(m, "POSTGRESQL", "172.31.14.23", "ha112-aurora", ls)               // later ones: the writer's IP (assetExpr selects server_ip)
	dasAddRow(m, "POSTGRESQL", "ha112-aurora-1", "ha112-aurora", ls)             // instance name rows without an IP (6 events)
	for _, a := range []string{"db-ZXCVBNMASDFGH", "172.31.14.23", "ha112-aurora-1"} {
		if got := resolveDASCluster(m, "POSTGRESQL", a); got != "ha112-aurora" {
			t.Fatalf("%s -> %q", a, got)
		}
	}
	// Incremental merge: rows with identifiers remain from the earlier scan, the name comes from the later scan.
	early, late := map[string]string{}, map[string]string{}
	dasAddRow(early, "POSTGRESQL", "db-ZXCVBNMASDFGH", "cluster-ABCDEFGHIJKLMN", ls)
	dasAddRow(late, "POSTGRESQL", "172.31.14.23", "ha112-aurora", ls)
	merged := map[string]string{}
	for k, v := range early {
		merged[k] = v
	}
	for k, v := range late {
		merged[k] = v
	}
	if got := resolveDASCluster(merged, "POSTGRESQL", "db-ZXCVBNMASDFGH"); got != "ha112-aurora" {
		t.Fatalf("incremental merge: %q", got)
	}
	// If the name was never resolved all rows merge on the identifier (a single cluster).
	only := map[string]string{}
	dasAddRow(only, "POSTGRESQL", "db-ZXCVBNMASDFGH", "cluster-ABCDEFGHIJKLMN", ls)
	dasAddRow(only, "POSTGRESQL", "172.31.14.23", "cluster-ABCDEFGHIJKLMN", ls)
	if resolveDASCluster(only, "POSTGRESQL", "db-ZXCVBNMASDFGH") != resolveDASCluster(only, "POSTGRESQL", "172.31.14.23") {
		t.Fatal("unresolved stream must still be one cluster")
	}

	active := []monitoredActive{
		{"POSTGRESQL", "ha112-pg", ""},     // CloudWatch RDS
		{"POSTGRESQL", "ha112-aurora", ""}, // CloudWatch Aurora
		{"POSTGRESQL", "db-ZXCVBNMASDFGH", ""},
		{"POSTGRESQL", "172.31.14.23", ""},
		{"POSTGRESQL", "ha112-aurora-1", ""},
		{"POSTGRESQL", "ip-172-31-40-125", ""}, // own server: syslog/Filebeat host name
	}
	for i := range active {
		active[i].cluster = resolveDASCluster(m, active[i].engine, active[i].asset)
	}
	targets := []monitoredTarget{ // manually added: RDS endpoint, Aurora cluster endpoint, the own server's private IP
		{engine: "POSTGRESQL", host: "ha112-pg.abc.us-east-1.rds.amazonaws.com", asset: "ha112-pg.abc.us-east-1.rds.amazonaws.com"},
		{engine: "POSTGRESQL", host: "ha112-aurora.cluster-abc.us-east-1.rds.amazonaws.com", asset: "ha112-aurora.cluster-abc.us-east-1.rds.amazonaws.com"},
		{engine: "POSTGRESQL", host: "172.31.40.125", asset: "172.31.40.125"},
	}
	if got := countMonitoredUnion(targets, active); got != 3 {
		t.Fatalf("mix with targets = %d, want 3", got)
	}
	if got := countMonitoredUnion(nil, active); got != 3 {
		t.Fatalf("mix without targets = %d, want 3", got)
	}
	if ipFromAWSName("ip-172-31-40-125.ec2.internal") != "172.31.40.125" || ipFromAWSName("ip-300-1-1-1") != "" || ipFromAWSName("pghost") != "" {
		t.Fatal("ipFromAWSName")
	}
}

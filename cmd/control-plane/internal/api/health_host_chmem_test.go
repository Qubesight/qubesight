// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/hostres"
)

// 2.0.140 chmem: health_host_memory also says when ClickHouse's own ceiling is far below what the host allows (lab node 1, Dec 11: 4.3 GB container,
// ceiling 3,435,973,836 bytes, on a 31.3 GiB host; node 2 has no container limit).
func TestHealthHostMemoryFlagsClickHouseLimitFarBelowTheHost(t *testing.T) {
	now := time.Now().UTC()
	snap := func(total uint64) *hostres.Snapshot {
		s := hostSnap(now, 40, 10, 50)
		s.Memory = &hostres.Memory{Total: total, Available: total / 2, UsedPercent: 50, Source: hostres.SourceHost}
		return s
	}
	node := func(name string, total, chCap uint64) hostNode {
		n := buildHostNode(name, hostRoleFull, &workerBeat{At: now, HostResources: snap(total)}, nil, now)
		n.CHMemCap = chCap
		return n
	}
	v := hostResourcesView{Nodes: []hostNode{
		node("node-1", 33647652864, 3435973836),  // 31.3 GiB host, 4G container
		node("node-2", 24696061952, 19756849561), // no container limit: ClickHouse sees the host
		node("node-3", 33647652864, 6012954214),  // corrected: 7G
	}}
	ms := chMemLimitMatches(v, 60)
	if len(ms) != 1 || ms[0].Fingerprint != "ch_mem_limit|node-1" {
		t.Fatalf("want exactly node-1: %+v", ms)
	}
	m := ms[0]
	for _, w := range []string{"node-1", "3.2 GB", "31.3 GB", "7G", "--resize-clickhouse"} {
		if !strings.Contains(m.Summary+m.SummaryEN, w) {
			t.Errorf("summary lacks %q: %s", w, m.SummaryEN)
		}
	}
	if m.TitleEN == "" || m.SummaryEN == "" || m.Title == m.TitleEN {
		t.Errorf("both languages are needed: %q / %q", m.Title, m.TitleEN)
	}
	// witness, unknown ceiling: nothing to say
	w := node("node-5", 33647652864, 3435973836)
	w.Role = hostRoleWitness
	u := node("node-6", 33647652864, 0)
	if got := chMemLimitMatches(hostResourcesView{Nodes: []hostNode{w, u}}, 60); len(got) != 0 {
		t.Errorf("witness / unknown ceiling must not alarm: %+v", got)
	}
}

// containerNode is an install that came by GUI patch: the worker has no /proc mount, so its memory is the container's view (the 1 GB worker limit,
// Source container), and the only trustworthy host total is what ClickHouse reports about itself.
func containerNode(name string, workerLimit, chCap, chHost uint64) hostNode {
	now := time.Now().UTC()
	s := hostSnap(now, 40, 10, 50)
	s.HostProc, s.ProcConfigured, s.PathsConfigured = false, false, false
	s.Memory = &hostres.Memory{Total: workerLimit, Available: workerLimit / 2, UsedPercent: 50, Source: hostres.SourceContainer, Limited: true}
	n := buildHostNode(name, hostRoleFull, &workerBeat{At: now, HostResources: s}, nil, now)
	n.CHMemCap, n.CHHostMem = chCap, chHost
	return n
}

// Round 9 (R9-2): lab node 1 had memory source "container", ceiling 3,435,973,836 and a 33.6 GB host, and the finding never fired because it needed the
// worker's /proc. The host total now comes from ClickHouse (OSMemoryTotal) when the worker cannot say.
func TestClickHouseLimitFindingFiresWithoutTheWorkerProcMount(t *testing.T) {
	n := containerNode("node-1", 1<<30, 3435973836, 33647652864)
	if n.MemCPUEvaluated {
		t.Fatal("precondition: memory/CPU are not evaluated on this node")
	}
	ms := chMemLimitMatches(hostResourcesView{Nodes: []hostNode{n}}, 60)
	if len(ms) != 1 || ms[0].Fingerprint != "ch_mem_limit|node-1" {
		t.Fatalf("want the finding for node-1: %+v", ms)
	}
	for _, w := range []string{"3.2 GB", "31.3 GB", "7G", "--resize-clickhouse"} {
		if !strings.Contains(ms[0].Summary+ms[0].SummaryEN, w) {
			t.Errorf("summary lacks %q: %s", w, ms[0].SummaryEN)
		}
	}
	if ms[0].Evidence["host_memory_source"] != "clickhouse_os_memory_total" || ms[0].Evidence["host_memory_bytes"] != uint64(33647652864) {
		t.Errorf("evidence must name the source of the host total: %+v", ms[0].Evidence)
	}
	// The worker's container view is NOT the server: a 1 GB worker limit (or an unlimited container meminfo) must never be used as the host total.
	// Total unknown (ClickHouse did not report it): no guess, no finding.
	if got := chMemLimitMatches(hostResourcesView{Nodes: []hostNode{containerNode("node-1", 1<<30, 3435973836, 0)}}, 60); len(got) != 0 {
		t.Errorf("unknown host memory must not alarm: %+v", got)
	}
	// A container without a limit: ClickHouse's ceiling follows the host and never qualifies.
	if got := chMemLimitMatches(hostResourcesView{Nodes: []hostNode{containerNode("node-2", 1<<30, 26917219942, 33647652864)}}, 60); len(got) != 0 {
		t.Errorf("a ClickHouse without a container limit must not alarm: %+v", got)
	}
	// Corrected node (7G container): gone.
	if got := chMemLimitMatches(hostResourcesView{Nodes: []hostNode{containerNode("node-1", 1<<30, 6012954214, 33647652864)}}, 60); len(got) != 0 {
		t.Errorf("a corrected limit must clear the finding: %+v", got)
	}
	// A worker that reads the server's /proc wins over ClickHouse's number.
	h := n
	h.Memory = &hostres.Memory{Total: 8 * (1 << 30), Source: hostres.SourceHost}
	h.CHHostMem = 33647652864
	if got := chHostMemory(h); got != 8*(1<<30) {
		t.Errorf("the server's /proc is the first source: %d", got)
	}
}

// Round 9 (wider gap): without the /proc mount the memory and CPU alarms were silently not evaluated.
func TestHostMonitoringNotActiveIsSaid(t *testing.T) {
	n := containerNode("node-1", 1<<30, 3435973836, 33647652864)
	single := hostMonitorMatches(hostResourcesView{Nodes: []hostNode{n}})
	if len(single) != 1 || single[0].Fingerprint != "host_monitor|node-1" || single[0].Severity != "low" {
		t.Fatalf("want one low finding for node-1: %+v", single)
	}
	if !strings.Contains(single[0].SummaryEN, "install.sh --recreate") || !strings.Contains(single[0].Summary, "install.sh --recreate") || single[0].Title == single[0].TitleEN {
		t.Errorf("single server: the remedy and both languages are needed: %+v", single[0])
	}
	cl := hostMonitorMatches(hostResourcesView{Cluster: true, Nodes: []hostNode{n}})
	if len(cl) != 1 || !strings.Contains(cl[0].SummaryEN, "Re-render node files") || !strings.Contains(cl[0].SummaryEN, "do not use ./install.sh --recreate on the first node") {
		t.Errorf("cluster: the remedy must not recommend --recreate on the first node: %+v", cl)
	}
	// evaluated node, witness, unmeasured node: nothing to say
	now := time.Now().UTC()
	ok := buildHostNode("node-2", hostRoleFull, &workerBeat{At: now, HostResources: hostSnap(now, 40, 10, 50)}, nil, now)
	w := containerNode("node-3", 1<<30, 0, 0)
	w.Role = hostRoleWitness
	gone := buildHostNode("node-4", hostRoleFull, nil, nil, now)
	if got := hostMonitorMatches(hostResourcesView{Nodes: []hostNode{ok, w, gone}}); len(got) != 0 {
		t.Errorf("evaluated / witness / unmeasured nodes must not alarm: %+v", got)
	}
}

// Real ClickHouse (mandatory integration service): the ceiling and the server's memory come from ClickHouse itself, no worker mount involved.
func TestHostCHMemoryReadsCeilingAndServerMemory(t *testing.T) {
	env := newAlertEnv(t, "health-host-memory")
	ctx := context.Background()
	// The container limit: ClickHouse's own record (macro qs_memory_limit, written by the start wrapper) wins over this process's environment value.
	t.Setenv("LIMIT_CLICKHOUSE_MEMORY", "3G")
	got := hostCHMemory(ctx, env.conn, false, "node-x")
	m, ok := got["node-x"]
	if !ok || m.Cap == 0 || m.HostTotal == 0 || m.Cap > m.HostTotal {
		t.Fatalf("ceiling and server memory must both be known, the ceiling at most the server memory: %+v", got)
	}
	// QS_TEST_CH_LIMIT_WANT: set by the rig when the server was started with / without the wrapper (bytes the limit must read as).
	if want := os.Getenv("QS_TEST_CH_LIMIT_WANT"); want != "" {
		if fmt.Sprint(m.Limit) != want {
			t.Fatalf("limit = %d, want %s (wrapper macro first, LIMIT_CLICKHOUSE_MEMORY fallback)", m.Limit, want)
		}
	}
	// The same numbers reach the node view of a single server (no beat needed).
	v := env.eng.assurance.hostResources(ctx, false)
	if len(v.Nodes) != 1 || v.Nodes[0].CHMemCap == 0 || v.Nodes[0].CHHostMem == 0 {
		t.Fatalf("view = %+v", v.Nodes)
	}
}

// 2.0.140 (ClickHouse does not see the container limit on Docker 29 / cgroup v2): the finding also fires when the ceiling is above what the container limit
// allows, and only then. Table: reported ceiling, recorded container limit, host memory, fires?
func TestClickHouseCeilingAboveContainerLimitFinding(t *testing.T) {
	const gib = uint64(1) << 30
	for _, c := range []struct {
		name            string
		ceiling, limit  uint64
		host            uint64
		fires           bool
		wantRemedyInTxt bool
	}{
		{"Docker 29 defect: 1G container, ceiling 0.8 x host (6.2 GiB of 7.75)", 6655603507, gib, 8319504384, true, true},
		{"4G container on a 32 GB host, ceiling 0.8 x host", 26917219942, 4 * gib, 33647652864, true, true},
		{"correctly limited: ceiling exactly 0.8 x limit", 858993459, gib, 8319504384, false, false},
		{"podman lab node (detection works): 4G limit, ceiling 3,435,973,836", 3435973836, 4 * gib, 33647652864, false, false},
		{"limit larger than the host (not enforceable): ceiling is 0.8 x host, below 0.8 x limit", 6655603507, 16 * gib, 8319504384, false, false},
		{"limit unknown", 6655603507, 0, 8319504384, false, false},
		{"ceiling unknown", 0, gib, 8319504384, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := containerNode("node-1", 1<<30, c.ceiling, c.host)
			n.CHLimit = c.limit
			ms := chMemLimitMatches(hostResourcesView{Nodes: []hostNode{n}}, 60)
			ceilingFinding := 0
			for _, m := range ms {
				if m.Evidence["kind"] == "ceiling_above_container_limit" {
					ceilingFinding++
					if m.Fingerprint != "ch_mem_limit|node-1" {
						t.Errorf("fingerprint %q", m.Fingerprint)
					}
					for _, w := range []string{"--resize-clickhouse", "2.0.140"} {
						if !strings.Contains(m.Summary, w) || !strings.Contains(m.SummaryEN, w) {
							t.Errorf("both texts must name %q: %s | %s", w, m.Summary, m.SummaryEN)
						}
					}
					if m.Title == "" || m.TitleEN == "" || m.Summary == m.SummaryEN {
						t.Errorf("TR and EN texts: %+v", m)
					}
				}
			}
			if (ceilingFinding == 1) != c.fires {
				t.Fatalf("fires=%v want %v: %+v", ceilingFinding == 1, c.fires, ms)
			}
			if ceilingFinding > 1 || len(ms) > 1 {
				t.Errorf("one finding per node: %+v", ms)
			}
		})
	}
}

// The limit comes from system.macros (written by the start wrapper) first, and from this process's LIMIT_CLICKHOUSE_MEMORY only without it; both flow
// from the heartbeat facts of other nodes into the node view.
func TestCHLimitFlowsFromFactsToNode(t *testing.T) {
	now := time.Now().UTC()
	b := workerBeat{At: now, CHFacts: &workerCHFacts{MemCap: 6655603507, HostTotal: 8319504384, MemLimit: 1 << 30, At: now}}
	m := mergeBeatCHMemory(nil, map[string]workerBeat{"n2": b}, now)
	if m["n2"].Limit != 1<<30 {
		t.Fatalf("limit must travel with the facts: %+v", m)
	}
	nodes := []hostNode{{Node: "n2"}}
	fillCHMemory(nodes, m, false, "n1")
	if nodes[0].CHLimit != 1<<30 {
		t.Fatalf("node view: %+v", nodes[0])
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
)

func topologyOf(t *testing.T, ha *HealthAggregator) TopologyResponse {
	t.Helper()
	rr := httptest.NewRecorder()
	ha.TopologyHandler(rr, httptest.NewRequest(http.MethodGet, "/api/v1/system/topology", nil))
	var resp TopologyResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func nodeByID(resp TopologyResponse, id string) (NodeStatus, bool) {
	for _, n := range resp.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return NodeStatus{}, false
}

func hasEdge(resp TopologyResponse, src, dst string) bool {
	for _, e := range resp.Edges {
		if e.Source == src && e.Target == dst {
			return true
		}
	}
	return false
}

func touchesNode(resp TopologyResponse, id string) bool {
	for _, e := range resp.Edges {
		if e.Source == id || e.Target == id {
			return true
		}
	}
	return false
}

// If a locked store (cold tier / immutable archive) is configured it appears in the diagram with its own box and live probe and is
// connected from ClickHouse; if not configured it does not appear at all. Lab, Oct 27: the real locked store (the vault on .183) was missing from the diagram.
func TestTopologyShowsTheConfiguredLockedStore(t *testing.T) {
	t.Setenv("MINIO_ADDR", "")
	ha := newHealthAggregator()

	// not configured
	ha.lockedSrc = func() (string, bool) { return "", false }
	ha.probeLockedStore()
	resp := topologyOf(t, ha)
	if _, ok := nodeByID(resp, "locked-store"); ok || touchesNode(resp, "locked-store") {
		t.Fatalf("locked store shown although the cold tier is off: %+v", resp)
	}

	// configured and up
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	addr := ln.Addr().String()
	ha.lockedSrc = func() (string, bool) { return addr, true }
	ha.probeLockedStore()
	resp = topologyOf(t, ha)
	n, ok := nodeByID(resp, "locked-store")
	if !ok || n.Status != "online" || n.Host != addr || !hasEdge(resp, "clickhouse", "locked-store") {
		t.Fatalf("configured locked store: %+v", resp)
	}
	// a store on a separate server does not bring in the box of a local MinIO that is not installed (minio-s3 is a separate decision: hidden if idle)
	if _, ok := nodeByID(resp, "minio-s3"); !ok {
		t.Fatalf("minio-s3 must stay as decided by its own probe when the locked store is elsewhere")
	}

	// configured but unreachable: it is shown and shows the error (not hidden)
	ln.Close()
	time.Sleep(10 * time.Millisecond)
	ha.probeLockedStore()
	if n, ok := nodeByID(topologyOf(t, ha), "locked-store"); !ok || n.Status != "offline" {
		t.Fatalf("unreachable locked store: %+v %v", n, ok)
	}

	// setting removed: the box goes away too
	ha.lockedSrc = func() (string, bool) { return "", false }
	ha.probeLockedStore()
	if _, ok := nodeByID(topologyOf(t, ha), "locked-store"); ok {
		t.Fatal("locked store still shown after the cold tier was turned off")
	}
}

// In local mode the locked store is the same MinIO: there are not two boxes in the diagram.
func TestTopologyLocalLockedStoreReplacesTheMinioBox(t *testing.T) {
	t.Setenv("MINIO_ADDR", "minio:9000")
	ha := newHealthAggregator()
	ha.nodes["minio-s3"] = "online"
	ha.lockedSrc = func() (string, bool) { return "minio:9000", true }
	ha.mu.Lock()
	ha.lockedAddr, ha.nodes["locked-store"] = "minio:9000", "online"
	ha.mu.Unlock()
	resp := topologyOf(t, ha)
	if _, ok := nodeByID(resp, "minio-s3"); ok || touchesNode(resp, "minio-s3") {
		t.Fatalf("the same MinIO is shown twice: %+v", resp)
	}
	if !hasEdge(resp, "clickhouse", "locked-store") {
		t.Fatalf("locked store edge missing: %+v", resp.Edges)
	}
}

// The address comes from the cold-tier setting of the assurance service (cached for 30 s); 443 if an https endpoint has no port.
func TestLockedStoreEndpointComesFromTheColdTierSetting(t *testing.T) {
	a := &Assurance{}
	set := func(c coldtier.Config, on bool) {
		a.storeMu.Lock()
		a.storeSnap = storeSnapshot{at: time.Now(), cold: c, coldOn: on}
		a.storeMu.Unlock()
	}
	set(coldtier.Config{}, false)
	if _, ok := a.LockedStoreEndpoint(); ok {
		t.Fatal("cold tier off: no locked store")
	}
	set(coldtier.Config{Mode: coldtier.ModeExternal, Endpoint: "192.0.2.183:9400"}, true)
	if got, ok := a.LockedStoreEndpoint(); !ok || got != "192.0.2.183:9400" {
		t.Fatalf("vault: %q %v", got, ok)
	}
	set(coldtier.Config{Mode: coldtier.ModeExternal, Endpoint: "s3.corp.example", Secure: true}, true)
	if got, ok := a.LockedStoreEndpoint(); !ok || got != "s3.corp.example:443" {
		t.Fatalf("external S3: %q %v", got, ok)
	}
}

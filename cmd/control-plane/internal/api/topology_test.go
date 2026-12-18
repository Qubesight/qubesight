// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTopologyHandler_IncludesMetadataDBWithStrictIsolation(t *testing.T) {
	ha := NewHealthAggregator()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/topology", nil)
	rr := httptest.NewRecorder()

	ha.TopologyHandler(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", rr.Code)
	}

	body := rr.Body.String()

	// Ensure no passwords leaked in topology response
	if strings.Contains(body, "password") || strings.Contains(body, "secret") {
		t.Errorf("Topology response leaked credential keywords: %s", body)
	}

	var resp TopologyResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Failed to parse topology JSON: %v", err)
	}

	foundMetaDB := false
	for _, n := range resp.Nodes {
		if n.ID == "metadata-db" {
			foundMetaDB = true
			break
		}
	}
	if !foundMetaDB {
		t.Errorf("metadata-db node not found in topology response")
	}

	// Verify edges to metadata-db: ONLY control-plane can target metadata-db
	for _, edge := range resp.Edges {
		if edge.Target == "metadata-db" {
			if edge.Source != "control-plane" {
				t.Errorf("Illegal edge to metadata-db from %s (must only be control-plane)", edge.Source)
			}
		}
		if edge.Source == "metadata-db" {
			t.Errorf("metadata-db should not have outbound edge to %s", edge.Target)
		}
	}
}

func TestTopologyOptionalNodes_ReportIdleInsteadOfOffline(t *testing.T) {
	t.Setenv("TOPOLOGY_OPTIONAL_NODES", " minio-s3 , vector,,")
	optional := topologyOptionalNodes()
	if !optional["minio-s3"] || !optional["vector"] || len(optional) != 2 {
		t.Fatalf("beklenen isteğe bağlı düğümler minio-s3 ve vector, alınan: %v", optional)
	}

	results := map[string]string{"minio-s3": "offline", "vector": "online", "restore-mysql": "offline"}
	applyOptionalNodes(results, optional)
	if results["minio-s3"] != "idle" {
		t.Errorf("kurulmamış isteğe bağlı bileşen boşta olmalı, alınan %q", results["minio-s3"])
	}
	if results["vector"] != "online" {
		t.Errorf("çalışan isteğe bağlı bileşen çevrimiçi kalmalı, alınan %q", results["vector"])
	}
	if results["restore-mysql"] != "offline" {
		t.Errorf("isteğe bağlı olmayan bileşen çevrimdışı kalmalı, alınan %q", results["restore-mysql"])
	}

	t.Setenv("TOPOLOGY_OPTIONAL_NODES", "")
	if got := topologyOptionalNodes(); len(got) != 0 {
		t.Errorf("ayar boşken hiçbir düğüm isteğe bağlı olmamalı, alınan: %v", got)
	}
}

// In cluster mode the broker and PostgreSQL addresses are comma-separated lists; the component is up if any address in the list answers. Lab, Oct 27: because the list
// was taken for a single address, Redpanda (and PostgreSQL) always looked offline on the Operations screen.
func TestTopologyProbeUnderstandsClusterAddressLists(t *testing.T) {
	if got := kafkaProbeAddrs("192.0.2.183:29092, 192.0.2.128:29092,192.0.2.10:29092"); strings.Join(got, "|") != "192.0.2.183:29092|192.0.2.128:29092|192.0.2.10:29092" {
		t.Fatalf("broker listesi: %v", got)
	}
	if got := kafkaProbeAddrs(""); len(got) != 1 || got[0] != "redpanda:29092" {
		t.Fatalf("varsayılan broker: %v", got)
	}
	for _, c := range []struct{ hosts, ports, want string }{
		{"192.0.2.10,192.0.2.183", "5432,5432", "192.0.2.10:5432|192.0.2.183:5432"},
		{"192.0.2.10,192.0.2.183", "5432,6432", "192.0.2.10:5432|192.0.2.183:6432"},
		{"192.0.2.10,192.0.2.183", "5433", "192.0.2.10:5433|192.0.2.183:5433"},
		{"metadata-db", "", "metadata-db:5432"},
		{"metadata-db:5432", "", "metadata-db:5432"},
		{"", "", "metadata-db:5432"},
	} {
		if got := strings.Join(pgProbeAddrs(c.hosts, c.ports), "|"); got != c.want {
			t.Errorf("pgProbeAddrs(%q, %q) = %q, beklenen %q", c.hosts, c.ports, got, c.want)
		}
	}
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
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadAddr := dead.Addr().String()
	dead.Close()
	if got := checkAnyTCP([]string{deadAddr, ln.Addr().String()}); got != "online" {
		t.Fatalf("bir üye ayaktayken %q", got)
	}
	if got := checkAnyTCP([]string{deadAddr}); got != "offline" {
		t.Fatalf("hiçbiri ayakta değilken %q", got)
	}
}

// A deliberately not installed (idle) optional component does not appear in the diagram; the connection to it is removed too. Lab, Oct 27: the "MinIO - IDLE" box made people think
// MinIO was installed when it was not. A component that is installed but down (offline) is still shown.
func TestTopologyHidesUndeployedOptionalNodes(t *testing.T) {
	ha := NewHealthAggregator()
	ha.mu.Lock()
	ha.nodes["minio-s3"] = "idle"
	ha.nodes["restore-mysql"] = "offline"
	ha.mu.Unlock()
	rr := httptest.NewRecorder()
	ha.TopologyHandler(rr, httptest.NewRequest(http.MethodGet, "/api/v1/system/topology", nil))
	var resp TopologyResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, n := range resp.Nodes {
		ids[n.ID] = true
	}
	if ids["minio-s3"] {
		t.Fatal("kurulmamış MinIO şemada görünmemeli")
	}
	if !ids["restore-mysql"] || !ids["clickhouse"] {
		t.Fatalf("kurulu bileşenler görünmeli: %v", ids)
	}
	for _, e := range resp.Edges {
		if e.Source == "minio-s3" || e.Target == "minio-s3" {
			t.Fatalf("gizlenen bileşene bağlantı kalmamalı: %+v", e)
		}
	}
}

// Assurance -> Resource Health -> Platform components: in a cluster POSTGRES_PORT is a list too; the whole list must not be appended after every server
// (lab, Oct 27: "192.0.2.10:5432,5432,192.0.2.183:5432,5432").
func TestAssuranceComponentPostgresEndpointPairsHostsAndPorts(t *testing.T) {
	t.Setenv("POSTGRES_HOST", "192.0.2.10,192.0.2.183")
	t.Setenv("POSTGRES_PORT", "5432,5433")
	for _, c := range (&Assurance{}).baseComponents() {
		if c.ID == "postgres" {
			if want := "192.0.2.10:5432,192.0.2.183:5433"; c.Endpoint != want {
				t.Fatalf("postgres uç noktası %q, beklenen %q", c.Endpoint, want)
			}
			return
		}
	}
	t.Fatal("postgres bileşeni yok")
}

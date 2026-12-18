// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/kafkaauth"
)

type NodeStatus struct {
	ID     string `json:"id"`
	Status string `json:"status"` // "online", "offline", "degraded", "idle"
	Host   string `json:"host,omitempty"`
}

type Edge struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type TopologyResponse struct {
	Nodes []NodeStatus `json:"nodes"`
	Edges []Edge       `json:"edges"`
}

type HealthAggregator struct {
	mu    sync.RWMutex
	nodes map[string]string
	// lockedSrc returns the host:port address of the locked store (cold tier / immutable archive: the vault or an external S3); ok=false if no store is
	// configured. The setting is in PostgreSQL and the aggregator has no database: the assurance service wires in the source (SetLockedStoreSource).
	lockedSrc func() (string, bool)
	// lockedAddr is the address of the locked store configured at the last probe; if empty, the diagram has no locked store box.
	lockedAddr string
}

func NewHealthAggregator() *HealthAggregator {
	ha := newHealthAggregator()
	go ha.startProber()
	return ha
}

// newHealthAggregator builds the aggregator without starting the probe loop (tests call the probe themselves).
func newHealthAggregator() *HealthAggregator {
	return &HealthAggregator{
		nodes: map[string]string{
			"vector":        "offline",
			"redpanda":      "offline",
			"clickhouse":    "offline",
			"metadata-db":   "offline",
			"minio-s3":      "offline",
			"control-plane": "online",
			"ui":            "online",
			"worker":        "offline",
			"restore-mysql": "offline",
		},
	}
}

// SetLockedStoreSource wires in the address source of the locked store and probes the store immediately (then on every round).
func (ha *HealthAggregator) SetLockedStoreSource(src func() (string, bool)) {
	ha.mu.Lock()
	ha.lockedSrc = src
	ha.mu.Unlock()
	go ha.probeLockedStore()
}

// probeLockedStore probes the configured locked store over TCP; if none is configured the box is removed from the diagram.
func (ha *HealthAggregator) probeLockedStore() {
	ha.mu.RLock()
	src := ha.lockedSrc
	ha.mu.RUnlock()
	addr, status := "", ""
	if src != nil {
		if a, ok := src(); ok && strings.TrimSpace(a) != "" {
			addr = strings.TrimSpace(a)
			status = checkTCP(addr)
		}
	}
	ha.mu.Lock()
	ha.lockedAddr = addr
	if addr != "" {
		ha.nodes["locked-store"] = status
	} else {
		delete(ha.nodes, "locked-store")
	}
	ha.mu.Unlock()
}

// LockedStoreEndpoint is the host:port of the locked store if the cold tier is enabled (Operations -> System Topology probes it). The setting is read from a copy at most 30 s
// old (stores).
func (a *Assurance) LockedStoreEndpoint() (string, bool) {
	v := a.stores()
	if !v.coldOn || strings.TrimSpace(v.cold.Endpoint) == "" {
		return "", false
	}
	return s3HostPort(v.cold.Endpoint, v.cold.Secure), true
}

func topologyMinioAddr() string {
	if a := os.Getenv("MINIO_ADDR"); a != "" {
		return a
	}
	return "minio:9000"
}

func (ha *HealthAggregator) startProber() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	// Initial probe
	ha.probeAll()

	for range ticker.C {
		ha.probeAll()
	}
}

func (ha *HealthAggregator) probeAll() {
	workerHost := "worker:8088"
	if wURL := os.Getenv("WORKER_URL"); wURL != "" {
		if u, err := url.Parse(wURL); err == nil && u.Host != "" {
			workerHost = u.Host
		}
	}
	chAddr := os.Getenv("CLICKHOUSE_ADDR")
	if chAddr == "" {
		chAddr = "clickhouse:9000"
	}
	vectorAddr := os.Getenv("VECTOR_ADDR")
	if vectorAddr == "" {
		vectorAddr = "vector:5140"
	}
	uiAddr := os.Getenv("UI_ADDR")
	if uiAddr == "" {
		uiAddr = "ui:3000"
	}
	restoreMysqlAddr := restoreMySQLProbeAddress()
	minioAddr := topologyMinioAddr()
	targets := map[string][]string{
		"vector":        {vectorAddr},
		"redpanda":      kafkaProbeAddrs(os.Getenv("KAFKA_BROKERS")),
		"ui":            {uiAddr},
		"worker":        {workerHost},
		"restore-mysql": {restoreMysqlAddr},
		"clickhouse":    {chAddr},
		"minio-s3":      {minioAddr},
		"metadata-db":   pgProbeAddrs(os.Getenv("POSTGRES_HOST"), os.Getenv("POSTGRES_PORT")),
	}

	results := make(map[string]string, len(targets)+1)
	results["control-plane"] = "online"

	var wg sync.WaitGroup
	var resMu sync.Mutex

	// In a cluster the internal Kafka listener uses TLS (QUBESIGHT_KAFKA_TLS_CA): the probe completes the handshake and closes TLS properly. Previously every control-plane opened and closed a plain TCP connection every
	// 10 s; each time the broker saw a half-finished TLS connection (lab, Nov 23: a "non-properly terminated" TLS line every
	// 10 s in the witness node's log).
	kafkaTLS, kafkaTLSErr := kafkaProbeTLS()
	for node, addrs := range targets {
		wg.Add(1)
		go func(n string, a []string) {
			defer wg.Done()
			var status string
			if n == "redpanda" && (kafkaTLS != nil || kafkaTLSErr != nil) {
				status = checkAnyTLS(a, kafkaTLS)
			} else {
				status = checkAnyTCP(a)
			}
			resMu.Lock()
			results[n] = status
			resMu.Unlock()
		}(node, addrs)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		ha.probeLockedStore()
	}()

	wg.Wait()

	applyOptionalNodes(results, topologyOptionalNodes())
	ha.mu.Lock()
	for k, v := range results {
		ha.nodes[k] = v
	}
	ha.mu.Unlock()
}

// hideUndeployed removes components deliberately not deployed (idle) in this installation, and the connections to them, from the diagram: the "MinIO - IDLE" box
// made people think MinIO was installed when it was not (lab, Oct 27).
func hideUndeployed(nodes []NodeStatus, edges []Edge) TopologyResponse {
	resp := TopologyResponse{Nodes: []NodeStatus{}, Edges: []Edge{}}
	hidden := map[string]bool{}
	for _, n := range nodes {
		if n.Status == "idle" {
			hidden[n.ID] = true
			continue
		}
		resp.Nodes = append(resp.Nodes, n)
	}
	for _, e := range edges {
		if !hidden[e.Source] && !hidden[e.Target] {
			resp.Edges = append(resp.Edges, e)
		}
	}
	return resp
}

// applyOptionalNodes turns the probe result of a deliberately not installed (optional) component into "idle" instead of
// "offline" (error); a running optional component and non-optional components are unchanged.
func applyOptionalNodes(results map[string]string, optional map[string]bool) {
	for node, status := range results {
		if status == "offline" && optional[node] {
			results[node] = "idle"
		}
	}
}

// topologyOptionalNodes returns the components deliberately not deployed in this installation, from TOPOLOGY_OPTIONAL_NODES (comma-separated node ids, e.g. "minio-s3,restore-mysql").
// If it is unset no node is treated as optional
// (the behaviour of existing installations does not change); the clean-install script sets it for the unused minio/restore-mysql.
func topologyOptionalNodes() map[string]bool {
	raw := os.Getenv("TOPOLOGY_OPTIONAL_NODES")
	nodes := make(map[string]bool)
	for _, id := range strings.Split(raw, ",") {
		if id = strings.TrimSpace(id); id != "" {
			nodes[id] = true
		}
	}
	return nodes
}

// kafkaProbeAddrs and pgProbeAddrs: in cluster mode KAFKA_BROKERS and POSTGRES_HOST/POSTGRES_PORT are comma-separated lists (every broker, every
// Patroni member). When the list was taken for a single address and probed, the component always looked "offline" (lab, Oct 27: Redpanda ERR on the Operations screen).
func kafkaProbeAddrs(brokers string) []string {
	var out []string
	for _, b := range strings.Split(brokers, ",") {
		if b = strings.TrimSpace(b); b != "" {
			out = append(out, b)
		}
	}
	if len(out) == 0 {
		return []string{"redpanda:29092"}
	}
	return out
}

func pgProbeAddrs(hosts, ports string) []string {
	var hs, ps []string
	for _, h := range strings.Split(hosts, ",") {
		if h = strings.TrimSpace(h); h != "" {
			hs = append(hs, h)
		}
	}
	for _, p := range strings.Split(ports, ",") {
		if p = strings.TrimSpace(p); p != "" {
			ps = append(ps, p)
		}
	}
	if len(hs) == 0 {
		return []string{"metadata-db:5432"}
	}
	out := make([]string, 0, len(hs))
	for i, h := range hs {
		if _, _, err := net.SplitHostPort(h); err == nil {
			out = append(out, h)
			continue
		}
		port := "5432"
		switch {
		case i < len(ps):
			port = ps[i]
		case len(ps) > 0:
			port = ps[len(ps)-1]
		}
		out = append(out, net.JoinHostPort(h, port))
	}
	return out
}

// checkAnyTCP: the component is up if one of the addresses answers (in a cluster one member going down does not take the component down; details are on the Cluster tab).
func checkAnyTCP(addrs []string) string {
	res := make(chan string, len(addrs))
	for _, a := range addrs {
		go func(a string) { res <- checkTCP(a) }(a)
	}
	status := "offline"
	for range addrs {
		if <-res == "online" {
			status = "online"
		}
	}
	return status
}

// kafkaProbeTLS: the TLS setting of the probe if the cluster's Kafka CA is given. If the CA cannot be read it is an error (the probe still tries TLS, it does not fall back to plain TCP:
// a plain connection to a TLS listener leaves a half-open connection on the broker).
var kafkaProbeTLSOnce struct {
	sync.Once
	cfg *tls.Config
	err error
}

func kafkaProbeTLS() (*tls.Config, error) {
	kafkaProbeTLSOnce.Do(func() {
		cfg, err := kafkaauthTLSFromEnv()
		if err != nil {
			log.Printf("[topology] could not read the Kafka TLS CA, the Redpanda probe will use TLS without verification: %v", err)
		}
		kafkaProbeTLSOnce.cfg, kafkaProbeTLSOnce.err = cfg, err
	})
	return kafkaProbeTLSOnce.cfg, kafkaProbeTLSOnce.err
}

// checkAnyTLS: the component is up if the TLS handshake succeeds on one of the addresses. The connection is closed with Close (close_notify is sent).
func checkAnyTLS(addrs []string, cfg *tls.Config) string {
	res := make(chan string, len(addrs))
	for _, a := range addrs {
		go func(a string) { res <- checkTLS(a, cfg) }(a)
	}
	status := "offline"
	for range addrs {
		if <-res == "online" {
			status = "online"
		}
	}
	return status
}

func checkTLS(address string, base *tls.Config) string {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} //nolint:gosec // CA okunamadıysa yalnız erişilebilirlik yoklanır, veri gönderilmez
	if base != nil {
		cfg = base.Clone()
		if host, _, err := net.SplitHostPort(address); err == nil {
			cfg.ServerName = host
		}
	}
	d := &net.Dialer{Timeout: 2 * time.Second}
	conn, err := tls.DialWithDialer(d, "tcp", address, cfg)
	if err != nil {
		// Even if the certificate could not be verified the listener answered (the handshake started): the component is up, details are on the Cluster tab.
		var ce *tls.CertificateVerificationError
		if errors.As(err, &ce) {
			return "online"
		}
		return "offline"
	}
	_ = conn.Close()
	return "online"
}

func checkTCP(address string) string {
	conn, err := net.DialTimeout("tcp", address, 500*time.Millisecond)
	if err != nil {
		return "offline"
	}
	if conn != nil {
		conn.Close()
		return "online"
	}
	return "offline"
}

func restoreMySQLProbeAddress() string {
	if addr := os.Getenv("RESTORE_MYSQL_ADDR"); addr != "" {
		return addr
	}
	// The hybrid installation publishes MySQL on the worker's host. Compose
	// service names only resolve inside the remote container network.
	if wURL := os.Getenv("WORKER_URL"); wURL != "" {
		if u, err := url.Parse(wURL); err == nil && u.Hostname() != "" {
			return net.JoinHostPort(u.Hostname(), "3306")
		}
	}
	return "qubesight_restore_mysql:3306"
}

func (ha *HealthAggregator) TopologyHandler(w http.ResponseWriter, r *http.Request) {
	ha.mu.RLock()
	defer ha.mu.RUnlock()

	nodes := []NodeStatus{
		{ID: "database-clients", Status: "online", Host: "client"},
		{ID: "vector", Status: ha.nodes["vector"], Host: "vector"},
		{ID: "redpanda", Status: ha.nodes["redpanda"], Host: "redpanda"},
		{ID: "control-plane", Status: ha.nodes["control-plane"], Host: "control-plane"},
		{ID: "ui", Status: ha.nodes["ui"], Host: "ui"},
		{ID: "worker", Status: ha.nodes["worker"], Host: "worker"},
		{ID: "restore-mysql", Status: ha.nodes["restore-mysql"], Host: "restore-mysql"},
		{ID: "clickhouse", Status: ha.nodes["clickhouse"], Host: "clickhouse"},
		{ID: "minio-s3", Status: ha.nodes["minio-s3"], Host: "minio"},
		{ID: "metadata-db", Status: ha.nodes["metadata-db"], Host: "metadata-db"},
	}

	edges := []Edge{
		{Source: "database-clients", Target: "vector"},
		{Source: "vector", Target: "redpanda"},
		{Source: "redpanda", Target: "control-plane"},
		{Source: "control-plane", Target: "clickhouse"},
		{Source: "control-plane", Target: "worker"},
		{Source: "worker", Target: "restore-mysql"},
		{Source: "worker", Target: "clickhouse"},
		{Source: "ui", Target: "control-plane"},
		{Source: "clickhouse", Target: "minio-s3"},
		{Source: "control-plane", Target: "metadata-db"},
	}

	// Locked store (immutable archive): if configured, it has its own box and live probe; ClickHouse blocks write to it with s3().
	if ha.lockedAddr != "" {
		nodes = append(nodes, NodeStatus{ID: "locked-store", Status: ha.nodes["locked-store"], Host: ha.lockedAddr})
		edges = append(edges, Edge{Source: "clickhouse", Target: "locked-store"})
		// In local mode the locked store is the same MinIO: the same store does not appear as two boxes.
		if sameHostPort(ha.lockedAddr, topologyMinioAddr()) {
			nodes, edges = withoutNode(nodes, edges, "minio-s3")
		}
	}

	resp := hideUndeployed(nodes, edges)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// withoutNode removes the node and the connections that touch it.
func withoutNode(nodes []NodeStatus, edges []Edge, id string) ([]NodeStatus, []Edge) {
	var ns []NodeStatus
	for _, n := range nodes {
		if n.ID != id {
			ns = append(ns, n)
		}
	}
	var es []Edge
	for _, e := range edges {
		if e.Source != id && e.Target != id {
			es = append(es, e)
		}
	}
	return ns, es
}

func sameHostPort(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// kafkaauthTLSFromEnv: can be replaced in tests.
var kafkaauthTLSFromEnv = kafkaauth.TLSFromEnv

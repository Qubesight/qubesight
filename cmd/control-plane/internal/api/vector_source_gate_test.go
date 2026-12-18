// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The Vector side of the ingest source allow list (source_gate / source_route / rejected_summary). The structure tests run without docker; the behaviour tests run with the real Vector
// binary (vector test, pipeline/vector/tests/source_gate_*.yaml) and are skipped if docker or the image is missing.

const testGateToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func enforceTestGate() ingestGate {
	return ingestGate{Enforce: true, CIDRs: []string{"10.1.2.3/32", "192.0.2.0/24"}, Token: testGateToken, Marker: "enforce-test"}
}

type vectorDoc struct {
	Transforms map[string]map[string]any `yaml:"transforms"`
	Sinks      map[string]map[string]any `yaml:"sinks"`
}

func parseVectorDoc(t *testing.T, cfg []byte) vectorDoc {
	t.Helper()
	var d vectorDoc
	if err := yaml.Unmarshal(cfg, &d); err != nil {
		t.Fatalf("üretilen yapılandırma YAML değil: %v", err)
	}
	return d
}

func inputsOf(c map[string]any) []string {
	var out []string
	if l, ok := c["inputs"].([]any); ok {
		for _, x := range l {
			out = append(out, x.(string))
		}
	}
	return out
}

func TestVectorGateEnforceRendersTheRouteRejectBranchAndEveryCIDR(t *testing.T) {
	cfg, err := renderVectorConfigWith(nil, enforceTestGate())
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	if !strings.HasPrefix(s, vectorMarkerPrefix+"enforce-test\n") {
		t.Fatalf("işaret ilk satırda olmalı:\n%s", s[:120])
	}
	for _, want := range []string{
		`if !allowed { allowed = ip_cidr_contains("10.1.2.3/32", peer) ?? false }`,
		`if !allowed { allowed = ip_cidr_contains("192.0.2.0/24", peer) ?? false }`,
		`internal = qi.t == "` + testGateToken + `"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("üretilen yapılandırmada %q yok", want)
		}
	}
	d := parseVectorDoc(t, cfg)
	if got := strings.Join(inputsOf(d.Transforms["parse_raw"]), ","); got != "source_route.allowed" {
		t.Errorf("parse_raw yalnız izinli dalı okumalı: %s", got)
	}
	if got := strings.Join(inputsOf(d.Transforms["rejected_sources"]), ","); got != "source_route._unmatched" {
		t.Errorf("reddedilen dal: %s", got)
	}
	if d.Transforms["rejected_summary"]["type"] != "reduce" {
		t.Errorf("reddedilenler adres başına özetlenmeli: %v", d.Transforms["rejected_summary"])
	}
	// 2.0.108: the summaries go not from the disk-buffered redpanda_out but from a separate memory-buffered output (in Vector 0.38 the record that reduce flushes with its timer
	// waited in the disk buffer until the next allowed line) and are flushed after 5 s of silence.
	if got := strings.Join(inputsOf(d.Sinks["redpanda_out"]), ","); got != "apply_policies" {
		t.Errorf("disk tamponlu Kafka çıkışı yalnız olayları taşımalı: %s", got)
	}
	if got := strings.Join(inputsOf(d.Sinks["rejected_out"]), ","); got != "rejected_summary" {
		t.Errorf("red özetleri ayrı Kafka çıkışından gitmeli: %s", got)
	}
	if b, _ := d.Sinks["rejected_out"]["buffer"].(map[string]any); b == nil || b["type"] != "memory" || b["when_full"] != "drop_newest" {
		t.Errorf("red özeti çıkışı bellek tamponlu ve bekletmesiz olmalı: %v", d.Sinks["rejected_out"]["buffer"])
	}
	if d.Sinks["rejected_out"]["topic"] != "raw-db-logs" || d.Sinks["rejected_out"]["type"] != "kafka" {
		t.Errorf("red özeti çıkışı: %v", d.Sinks["rejected_out"])
	}
	if e := fmt.Sprint(d.Transforms["rejected_summary"]["expire_after_ms"]); e != "5000" {
		t.Errorf("red özeti en geç 5 sn sessizlikte boşalmalı: expire_after_ms=%s", e)
	}
	// The raw configuration editor must accept the product's own (allow-listed) configuration.
	if err := validateVectorConfig(s); err != nil {
		t.Fatalf("izin listeli yapılandırma doğrulayıcıdan geçmeli: %v", err)
	}
}

func TestVectorGateOffKeepsTheDirectPathAndStillStripsTheInternalPrefix(t *testing.T) {
	cfg, err := renderVectorConfigWith(nil, ingestGate{Token: testGateToken, Marker: "off-test"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	d := parseVectorDoc(t, cfg)
	if _, ok := d.Transforms["source_route"]; ok {
		t.Error("kapalıyken yönlendirme dalı olmamalı")
	}
	if _, ok := d.Transforms["rejected_summary"]; ok {
		t.Error("kapalıyken red özeti olmamalı")
	}
	if strings.Contains(s, "ip_cidr_contains") || strings.Contains(s, "qs_source_allowed") {
		t.Error("kapalıyken adres denetimi yapılmamalı")
	}
	if got := strings.Join(inputsOf(d.Transforms["parse_raw"]), ","); got != "source_gate" {
		t.Errorf("parse_raw kapıdan okumalı: %s", got)
	}
	if got := strings.Join(inputsOf(d.Sinks["redpanda_out"]), ","); got != "apply_policies" {
		t.Errorf("kapalıyken Kafka girdisi: %s", got)
	}
	if _, ok := d.Sinks["rejected_out"]; ok {
		t.Error("kapalıyken red özeti çıkışı olmamalı")
	}
	if !strings.Contains(s, `.message = qi.rest`) {
		t.Error("iç iletim öneki her modda silinmeli")
	}
}

func TestVectorGateRejectsAMalformedToken(t *testing.T) {
	for _, tok := range []string{"x", strings.Repeat("A", 64), testGateToken + `" }`} {
		if _, err := renderVectorConfigWith(nil, ingestGate{Token: tok}); err == nil {
			t.Errorf("geçersiz belirteç (%q) yapılandırmaya gömülmemeli", tok)
		}
	}
}

func TestReadVectorMarker(t *testing.T) {
	dir := t.TempDir()
	if m, exists, err := readVectorMarker(filepath.Join(dir, "yok.yaml")); exists || err != nil || m != "" {
		t.Fatalf("olmayan dosya: %q %v %v", m, exists, err)
	}
	old := filepath.Join(dir, "old.yaml")
	_ = os.WriteFile(old, []byte("sources:\n  syslog_in:\n"), 0o644)
	if m, exists, err := readVectorMarker(old); !exists || err != nil || m != "" {
		t.Fatalf("işaretsiz (eski sürüm) dosya: %q %v %v", m, exists, err)
	}
	cur, _ := renderVectorConfigWith(nil, enforceTestGate())
	p := filepath.Join(dir, "cur.yaml")
	_ = os.WriteFile(p, cur, 0o644)
	if m, exists, err := readVectorMarker(p); !exists || err != nil || m != "enforce-test" {
		t.Fatalf("işaret: %q %v %v", m, exists, err)
	}
	// The default configuration in the repository carries the "off" marker.
	repo, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "pipeline", "vector", "vector.yaml"))
	if err == nil && !strings.HasPrefix(string(repo), vectorMarkerPrefix+"off\n") {
		t.Fatal("pipeline/vector/vector.yaml 'off' işaretiyle başlamalı")
	}
}

// Real Vector: a line from a network/address on the list is parsed, one that is not is dropped and counted, a line that arrives with the internal forwarding token is accepted regardless of address
// and the prefix does not end up in the raw record, a forged prefix gains no trust.
func TestVectorSourceGateEnforceUnitTests(t *testing.T) {
	docker := requireVectorDocker(t)
	cfg, err := renderVectorConfigWith(nil, enforceTestGate())
	if err != nil {
		t.Fatal(err)
	}
	runVectorUnitTests(t, docker, string(cfg), "source_gate_enforce.yaml")
}

func TestVectorSourceGateOffUnitTests(t *testing.T) {
	docker := requireVectorDocker(t)
	cfg, err := renderVectorConfigWith(nil, ingestGate{Token: testGateToken, Marker: "off-test"})
	if err != nil {
		t.Fatal(err)
	}
	runVectorUnitTests(t, docker, string(cfg), "source_gate_off.yaml")
}

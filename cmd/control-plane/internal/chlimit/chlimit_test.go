// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chlimit

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var GiB = uint64(1) << 30

func TestRecommendedFollowsTheHost(t *testing.T) {
	for _, c := range []struct {
		host uint64
		want string
	}{
		{0, ""}, {4 * GiB, "4G"}, {8 * GiB, "4G"}, {16 * GiB, "4G"}, {20 * GiB, "5G"},
		{33647652864, "7G"}, // the lab's node 1 (31.3 GiB)
		{64 * GiB, "16G"}, {128 * GiB, "16G"},
	} {
		if got := Recommended(c.host); got != c.want {
			t.Errorf("Recommended(%d) = %q, want %q", c.host, got, c.want)
		}
	}
}

func TestAdaptOnlyTouchesTheShippedDefault(t *testing.T) {
	lab := uint64(33647652864)
	for _, c := range []struct {
		name, current, tps, auto string
		host                     uint64
		want                     string
		changed                  bool
	}{
		{"the lab's hand-written 4G on a 31 GiB host", "4G", "", "", lab, "7G", true},
		{"4096M is the same value as 4G", "4096M", "", "", lab, "7G", true},
		{"the compose default (no value)", "", "", "", lab, "7G", true},
		{"a value somebody chose stays", "5G", "", "", lab, "", false},
		{"a bigger tuned value stays", "12G", "", "", lab, "", false},
		{"pinned with CLICKHOUSE_LIMITS_AUTO=0", "4G", "", "0", lab, "", false},
		{"a capacity target decides the value", "4G", "5000", "", lab, "", false},
		{"small host: 4G is right", "4G", "", "", 16 * GiB, "", false},
		{"host memory unknown", "4G", "", "", 0, "", false},
		{"garbage is not the default", "lots", "", "", lab, "", false},
	} {
		got, changed := Adapt(c.current, c.host, c.tps, c.auto)
		if got != c.want || changed != c.changed {
			t.Errorf("%s: Adapt = (%q,%v), want (%q,%v)", c.name, got, changed, c.want, c.changed)
		}
	}
}

func TestAdaptCPUsFollowsTheHostOnlyFromTheTemplateValue(t *testing.T) {
	for _, c := range []struct {
		name, current, tps, auto string
		cores                    int
		want                     string
		changed                  bool
	}{
		{"lab node 1: 2.0 on 8 cores", "2.0", "", "", 8, "6.0", true},
		{"2 is the same value", "2", "", "", 8, "6.0", true},
		{"absent value", "", "", "", 16, "14.0", true},
		{"tuned 4.0 stays", "4.0", "", "", 8, "", false},
		{"pinned", "2.0", "", "0", 8, "", false},
		{"capacity target", "2.0", "5000", "", 8, "", false},
		{"4 cores: 2 is right", "2.0", "", "", 4, "", false},
		{"unknown cores", "2.0", "", "", 0, "", false},
	} {
		got, changed := AdaptCPUs(c.current, c.cores, c.tps, c.auto)
		if got != c.want || changed != c.changed {
			t.Errorf("%s: (%q,%v), want (%q,%v)", c.name, got, changed, c.want, c.changed)
		}
	}
}

func TestFarBelow(t *testing.T) {
	lab := uint64(33647652864)
	// node 1: 4.29 GB container limit -> ClickHouse ceiling 3,435,973,836 (the number in the lab's query_log)
	if !FarBelow(3435973836, lab, 60) {
		t.Error("node 1 (3.2 GiB ceiling on a 31 GiB host) must be flagged")
	}
	// node 2 without a container limit: ClickHouse sees the host (0.8 of 23 GiB)
	if FarBelow(uint64(0.8*float64(23*GiB)), 23*GiB, 60) {
		t.Error("a host-sized ceiling must not be flagged")
	}
	// the corrected node: 7G limit
	if FarBelow(uint64(0.8*float64(7*GiB)), lab, 60) {
		t.Error("the recommended limit must not be flagged")
	}
	// a 5G choice is a bit low, not far below
	if FarBelow(uint64(0.8*float64(5*GiB)), lab, 60) {
		t.Error("a 5G limit on a 31 GiB host is within 60 percent of the recommendation")
	}
	if FarBelow(3435973836, 8*GiB, 60) || FarBelow(0, lab, 60) || FarBelow(3435973836, 0, 60) {
		t.Error("small host, unknown ceiling and unknown host never qualify")
	}
}

func TestServerRatioEqualsMemoryXML(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "pipeline", "clickhouse", "memory.xml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`<max_server_memory_usage_to_ram_ratio>([0-9.]+)</max_server_memory_usage_to_ram_ratio>`).FindSubmatch(b)
	if m == nil {
		t.Fatal("ratio missing in memory.xml")
	}
	v, _ := strconv.ParseFloat(string(m[1]), 64)
	if v != ServerRatio {
		t.Fatalf("memory.xml ratio %v != chlimit.ServerRatio %v", v, ServerRatio)
	}
}

// TestShellRuleEqualsGoRule runs the sizing lines of install.sh for a range of host sizes and compares them with Adapt.
func TestShellRuleEqualsGoRule(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "\nch_size_memory() {")
	if i < 0 {
		t.Fatal("the adaptive ClickHouse memory function is missing in install.sh")
	}
	end := strings.Index(src[i+1:], "\n}\n")
	block := src[i+1:i+1+end+3] + "\nch_size_memory\n"
	for _, c := range []struct {
		host                     uint64
		current, tps, auto, want string
	}{
		{33647652864, "4G", "", "", "7G"}, {137438953472, "4G", "", "", "16G"}, {17179869184, "4G", "", "", "4G"}, {8589934592, "4G", "", "", "4G"},
		{0, "4G", "", "", "4G"}, {33647652864, "5G", "", "", "5G"}, {33647652864, "4G", "", "0", "4G"}, {33647652864, "4G", "9000", "", "4G"},
		{21474836480, "4G", "", "", "5G"},
	} {
		// docker is a function that prints the memory; env_get/env_force/info are stubs over shell variables.
		script := fmt.Sprintf(`EXPECTED_TPS=""
docker() { echo %d; }
info() { :; }
L() { printf '%%s' "$1"; }
V_CLICKHOUSE_MEMORY=%q; V_EXPECTED_TPS=%q; V_CLICKHOUSE_LIMITS_AUTO=%q
env_get() { eval "printf '%%s' \"\${V_$1:-}\""; }
env_force() { eval "V_$1=\"\$2\""; }
%s
echo "$V_CLICKHOUSE_MEMORY"`, c.host, c.current, c.tps, c.auto, block)
		out, err := exec.Command("bash", "-c", script).CombinedOutput()
		if err != nil {
			t.Fatalf("bash: %v\n%s", err, out)
		}
		got := strings.TrimSpace(string(out))
		if got != c.want {
			t.Errorf("shell host=%d current=%s tps=%s auto=%s: %q, want %q", c.host, c.current, c.tps, c.auto, got, c.want)
		}
		goWant, changed := Adapt(c.current, c.host, c.tps, c.auto)
		if !changed {
			goWant = c.current
		}
		if goWant != got {
			t.Errorf("Go rule (%q) and install.sh (%q) differ for host=%d current=%s tps=%s auto=%s", goWant, got, c.host, c.current, c.tps, c.auto)
		}
	}
}

// TestShellCPURuleEqualsGoRule runs the CPU lines of install.sh for several core counts and compares them with AdaptCPUs.
func TestShellCPURuleEqualsGoRule(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "\nch_size_cpus() {")
	if i < 0 {
		t.Fatal("the adaptive ClickHouse CPU function is missing in install.sh")
	}
	end := strings.Index(src[i+1:], "\n}\n")
	block := src[i+1:i+1+end+3] + "\nch_size_cpus\n"
	for _, c := range []struct {
		cores              int
		current, tps, auto string
	}{
		{8, "2.0", "", ""}, {16, "2.0", "", ""}, {4, "2.0", "", ""}, {3, "2.0", "", ""}, {2, "2.0", "", ""}, {8, "3.0", "", ""}, {8, "2.0", "", "0"}, {8, "2.0", "5000", ""}, {1, "2.0", "", ""},
	} {
		script := fmt.Sprintf(`ENV_CREATED=0; EXPECTED_TPS=""
docker() { echo %d; }
info() { :; }
L() { printf '%%s' "$1"; }
cap_cpu() { echo "$1"; }
V_CLICKHOUSE_CPUS=%q; V_EXPECTED_TPS=%q; V_CLICKHOUSE_LIMITS_AUTO=%q
env_get() { eval "printf '%%s' \"\${V_$1:-}\""; }
env_force() { eval "V_$1=\"\$2\""; }
%s
echo "$V_CLICKHOUSE_CPUS"`, c.cores, c.current, c.tps, c.auto, block)
		out, err := exec.Command("bash", "-c", script).CombinedOutput()
		if err != nil {
			t.Fatalf("bash: %v\n%s", err, out)
		}
		got := strings.TrimSpace(string(out))
		want, changed := AdaptCPUs(c.current, c.cores, c.tps, c.auto)
		if !changed {
			want = c.current
		}
		if got != want {
			t.Errorf("cores=%d current=%s tps=%s auto=%s: install.sh %q, Go rule %q", c.cores, c.current, c.tps, c.auto, got, want)
		}
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	d, _ := os.Getwd()
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(d, "install.sh")); err == nil {
			return d
		}
		d = filepath.Dir(d)
	}
	t.Fatal("repo root not found")
	return ""
}

func TestCeilingAndCeilingAboveLimit(t *testing.T) {
	const gib = uint64(1) << 30
	if got := Ceiling(gib); got != 858993459 {
		t.Fatalf("Ceiling(1 GiB) = %d, want floor(0.8 x 1 GiB) = 858993459", got)
	}
	for _, c := range []struct {
		cap, limit uint64
		want       bool
	}{
		{858993459, gib, false},       // exactly the ceiling
		{880000000, gib, false},       // within the rounding slack
		{6655603507, gib, true},       // 0.8 x host, the Docker 29 defect
		{3435973836, 4 * gib, false},  // podman node: ClickHouse read the limit itself
		{0, gib, false},               // ceiling unknown
		{6655603507, 0, false},        // limit unknown
		{6655603507, 16 * gib, false}, // limit above the host: nothing to enforce
	} {
		if got := CeilingAboveLimit(c.cap, c.limit); got != c.want {
			t.Errorf("CeilingAboveLimit(%d, %d) = %v, want %v", c.cap, c.limit, got, c.want)
		}
	}
}

// The start wrapper (pipeline/clickhouse/qs-start.sh) carries the ratio as a percentage; it must stay equal to ServerRatio (and memory.xml, see above).
func TestStartWrapperRatioEqualsServerRatio(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "pipeline", "clickhouse", "qs-start.sh"))
	if err != nil {
		t.Skipf("wrapper not found (no source tree): %v", err)
	}
	m := regexp.MustCompile(`(?m)^QS_RATIO_PERCENT=(\d+)$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("QS_RATIO_PERCENT not found in qs-start.sh")
	}
	pct, _ := strconv.Atoi(string(m[1]))
	if float64(pct)/100 != ServerRatio {
		t.Fatalf("qs-start.sh ratio %d%% != chlimit.ServerRatio %v", pct, ServerRatio)
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package chlimit is the one rule for the ClickHouse container memory limit (CLICKHOUSE_MEMORY in .env), shared by the join step and
// the health rule. install.sh carries the same rule in shell (TestShellRuleEqualsGoRule keeps them equal).
//
// The owner's rule (Oct 25): no fixed memory number; sizes follow the environment. The limit is the host's memory divided by four,
// at least 4G and at most 16G (the rest of the host is for the other services, the page cache and the OS). The shipped template value
// is 4G: a limit that still IS the template value was never set by anybody, so it is recomputed from the host. A different value is a
// deliberate setting and is never touched, and CLICKHOUSE_LIMITS_AUTO=0 pins even a 4G.
package chlimit

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	// ShippedDefault is CLICKHOUSE_MEMORY in the .env template and the compose default.
	ShippedDefault = "4G"
	// MinGiB and MaxGiB bound the adaptive value.
	MinGiB = 4
	MaxGiB = 16
	// ServerRatio is max_server_memory_usage_to_ram_ratio of pipeline/clickhouse/memory.xml (a test keeps the two equal): ClickHouse stops
	// queries at this share of the container limit.
	ServerRatio = 0.80
	gib         = uint64(1) << 30
)

// RecommendedGiB is the adaptive limit for a host with hostBytes of memory (0 when the memory is unknown).
func RecommendedGiB(hostBytes uint64) int {
	if hostBytes == 0 {
		return 0
	}
	g := int(hostBytes / gib / 4)
	if g < MinGiB {
		g = MinGiB
	}
	if g > MaxGiB {
		g = MaxGiB
	}
	return g
}

// Recommended is RecommendedGiB as a compose memory value ("7G"); "" when the host memory is unknown.
func Recommended(hostBytes uint64) string {
	g := RecommendedGiB(hostBytes)
	if g == 0 {
		return ""
	}
	return fmt.Sprintf("%dG", g)
}

// ParseBytes reads a compose memory value like 4G, 4096M, 512m (what .env and the install profile hold).
func ParseBytes(v string) (uint64, bool) {
	v = strings.TrimSpace(v)
	if len(v) < 2 {
		return 0, false
	}
	n, err := strconv.ParseUint(v[:len(v)-1], 10, 64)
	if err != nil {
		return 0, false
	}
	switch v[len(v)-1] {
	case 'G', 'g':
		return n * gib, true
	case 'M', 'm':
		return n << 20, true
	}
	return 0, false
}

// IsShippedDefault reports whether current is still the template value (an absent value is the compose default, which is the same).
func IsShippedDefault(current string) bool {
	if strings.TrimSpace(current) == "" {
		return true
	}
	b, ok := ParseBytes(current)
	return ok && b == uint64(MinGiB)*gib
}

// Adapt decides what CLICKHOUSE_MEMORY an install should carry. current is the value in .env, expectedTPS the persisted capacity target
// (a target means the sizing step chose the value), auto the CLICKHOUSE_LIMITS_AUTO setting. changed=false: leave the value alone.
func Adapt(current string, hostBytes uint64, expectedTPS, auto string) (want string, changed bool) {
	if strings.TrimSpace(auto) == "0" || strings.TrimSpace(expectedTPS) != "" || !IsShippedDefault(current) {
		return "", false
	}
	rec := RecommendedGiB(hostBytes)
	if rec <= MinGiB {
		return "", false
	}
	return fmt.Sprintf("%dG", rec), true
}

// RecommendedCap is the memory ceiling ClickHouse reports (max_server_memory_usage) when the container has the recommended limit.
func RecommendedCap(hostBytes uint64) uint64 {
	return uint64(float64(uint64(RecommendedGiB(hostBytes))*gib) * ServerRatio)
}

// FarBelow reports whether the ceiling ClickHouse works with (max_server_memory_usage, bytes) is below percent of what the recommended
// limit would give on this host. A host whose recommendation is the 4G floor never qualifies (nothing better to give); neither does an
// unknown ceiling or host.
func FarBelow(serverCap, hostBytes uint64, percent float64) bool {
	if serverCap == 0 || RecommendedGiB(hostBytes) <= MinGiB {
		return false
	}
	return float64(serverCap) < float64(RecommendedCap(hostBytes))*percent/100
}

// Ceiling is the memory ceiling (max_server_memory_usage) a container limit of limitBytes must give: ServerRatio of it, rounded down. The start wrapper
// (pipeline/clickhouse/qs-start.sh) writes exactly this number; a test keeps its percentage equal to ServerRatio.
func Ceiling(limitBytes uint64) uint64 { return uint64(float64(limitBytes) * ServerRatio) }

// ceilingSlack is how far above Ceiling(limit) a reported ceiling may be before it counts as "not derived from the limit" (rounding, a limit read a
// moment before a resize).
const ceilingSlack = 1.05

// CeilingAboveLimit reports whether the ceiling ClickHouse works with is above what its container limit allows. Either value unknown (0): false.
func CeilingAboveLimit(serverCap, limitBytes uint64) bool {
	if serverCap == 0 || limitBytes == 0 {
		return false
	}
	return float64(serverCap) > float64(Ceiling(limitBytes))*ceilingSlack
}

// ShippedCPUs is CLICKHOUSE_CPUS in the .env template and the compose default.
const ShippedCPUs = "2.0"

// RecommendedCPUs is the CPU ceiling for a host with hostCores cores: all but two (the ingest pipeline and the control plane keep two), at least 2, at
// most the cores (install.sh: "6 cores: 17 s, 2 cores: 44 s" on the lab's 8-core server). 0 when the cores are unknown.
func RecommendedCPUs(hostCores int) int {
	if hostCores <= 0 {
		return 0
	}
	c := hostCores - 2
	if c < 2 {
		c = 2
	}
	if c > hostCores {
		c = hostCores
	}
	return c
}

// IsShippedCPUs reports whether current is still the template value (an absent value is the compose default).
func IsShippedCPUs(current string) bool {
	current = strings.TrimSpace(current)
	if current == "" {
		return true
	}
	f, err := strconv.ParseFloat(current, 64)
	return err == nil && f == 2
}

// AdaptCPUs is Adapt for CLICKHOUSE_CPUS: a ceiling that is still the template's 2.0 follows the host's cores (lab node 1: 2 of 8 cores after the
// Dec 9 rebuild wrote the template values back).
func AdaptCPUs(current string, hostCores int, expectedTPS, auto string) (want string, changed bool) {
	if strings.TrimSpace(auto) == "0" || strings.TrimSpace(expectedTPS) != "" || !IsShippedCPUs(current) {
		return "", false
	}
	rec := RecommendedCPUs(hostCores)
	if rec <= 2 {
		return "", false
	}
	return fmt.Sprintf("%d.0", rec), true
}

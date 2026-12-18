// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package rpupgrade decides and drives the Redpanda broker upgrade of 2.0.141 (23.2 -> 26.2): pure decision functions, parsers of the rpk output
// the decisions rest on, the proof that the pipeline is drained, and a resumable runner over a small executor interface. It holds no I/O: the
// generic "Update infrastructure" mechanism (or the lab harness) implements Executor. Design and the reasons for every rule:
// docs/plans/REDPANDA_UPGRADE_2_0_141.md.
package rpupgrade

import (
	"fmt"
	"strconv"
	"strings"
)

// Version is a Redpanda version (v23.2.29 -> {23,2,29}).
type Version struct{ Major, Minor, Patch int }

func (v Version) String() string { return fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch) }

// Line is the feature release ("23.2").
func (v Version) Line() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// ParseVersion reads "v23.2.29", "23.2.29" or "23.2".
func ParseVersion(s string) (Version, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	p := strings.Split(s, ".")
	if len(p) < 2 || len(p) > 3 {
		return Version{}, fmt.Errorf("not a Redpanda version: %q", s)
	}
	var n [3]int
	for i, x := range p {
		v, err := strconv.Atoi(x)
		if err != nil || v < 0 {
			return Version{}, fmt.Errorf("not a Redpanda version: %q", s)
		}
		n[i] = v
	}
	return Version{n[0], n[1], n[2]}, nil
}

// ImageVersion reads the version from an image reference's tag ("docker.redpanda.com/redpandadata/redpanda:v26.2.8"). A digest-only or untagged
// reference has no version.
func ImageVersion(ref string) (Version, error) {
	ref = strings.TrimSpace(ref)
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	slash, colon := strings.LastIndex(ref, "/"), strings.LastIndex(ref, ":")
	if colon <= slash {
		return Version{}, fmt.Errorf("image has no tag: %q", ref)
	}
	return ParseVersion(ref[colon+1:])
}

// featureReleases is every Redpanda feature release in order (vendor release history). A broker may be upgraded by one feature release at a time
// (https://docs.redpanda.com/streaming/current/upgrade/rolling-upgrade.md); this is the list a hop-by-hop path would walk.
var featureReleases = []string{"23.2", "23.3", "24.1", "24.2", "24.3", "25.1", "25.2", "25.3", "26.1", "26.2", "26.3"}

// Hops is the feature releases a rolling (hop-by-hop) upgrade from -> to would pass through, the target included. Empty when to is not newer.
func Hops(from, to Version) ([]string, error) {
	fi, ti := indexOf(from.Line()), indexOf(to.Line())
	if fi < 0 || ti < 0 {
		return nil, fmt.Errorf("unknown feature release: %s -> %s", from.Line(), to.Line())
	}
	if ti <= fi {
		return []string{}, nil
	}
	return append([]string{}, featureReleases[fi+1:ti+1]...), nil
}

func indexOf(line string) int {
	for i, l := range featureReleases {
		if l == line {
			return i
		}
	}
	return -1
}

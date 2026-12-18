// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package vectorup decides and drives the upgrade of the Vector container of an existing installation (docs/plans/VECTOR_UPGRADE_2_0_141.md).
//
// Everything that decides is a pure function (version, compose shape, buffer depth, drain verdict, node order). The little that touches a host (read
// and write the compose file, deliver an image, validate the configuration with the new image, recreate the container, read the metrics) sits behind
// the Executor interface so the same decisions can run on one node (Community and Enterprise) and, node by node, on a cluster.
package vectorup

import (
	"strconv"
	"strings"
)

// TargetVersion and TargetImage are what 2.0.141 ships (deploy/images.lock). A test keeps them equal to the lock row.
const (
	TargetVersion = "0.64.0"
	TargetImage   = "timberio/vector:0.64.0-alpine"
	// Repository is the only image repository the upgrade replaces; a compose that names another one is the administrator's own and is left alone.
	Repository = "timberio/vector"
)

// Version is a Vector release number (0.MINOR.PATCH).
type Version struct{ Major, Minor, Patch int }

// ParseVersion reads "0.38.0", "v0.38.0", "0.38", "0.64.0-alpine", "vector 0.38.0 (x86_64-unknown-linux-musl ...)" (first token that looks like a version).
func ParseVersion(s string) (Version, bool) {
	for _, tok := range strings.Fields(strings.ReplaceAll(s, "-", " ")) {
		tok = strings.TrimPrefix(tok, "v")
		parts := strings.Split(tok, ".")
		if len(parts) < 2 || len(parts) > 3 {
			continue
		}
		var n [3]int
		ok := true
		for i, p := range parts {
			v, err := strconv.Atoi(p)
			if err != nil || v < 0 || len(p) > 4 {
				ok = false
				break
			}
			n[i] = v
		}
		if ok {
			return Version{n[0], n[1], n[2]}, true
		}
	}
	return Version{}, false
}

// ImageVersion is the version in the tag of an image reference ("timberio/vector:0.38.0-alpine"); a digest reference or a tag without a number has none.
func ImageVersion(ref string) (Version, bool) {
	if strings.Contains(ref, "@") {
		return Version{}, false
	}
	slash, colon := strings.LastIndex(ref, "/"), strings.LastIndex(ref, ":")
	if colon <= slash {
		return Version{}, false
	}
	return ParseVersion(ref[colon+1:])
}

// ImageRepository is the reference without tag and digest.
func ImageRepository(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if colon, slash := strings.LastIndex(ref, ":"), strings.LastIndex(ref, "/"); colon > slash {
		ref = ref[:colon]
	}
	// "localhost/" is how Podman names a locally loaded image, not a registry: the same image as the bare repository.
	return strings.TrimPrefix(strings.TrimPrefix(ref, "docker.io/"), "localhost/")
}

// Less orders versions.
func (v Version) Less(o Version) bool {
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor < o.Minor
	}
	return v.Patch < o.Patch
}

func (v Version) String() string {
	return strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor) + "." + strconv.Itoa(v.Patch)
}

// NeedsInterpolationSwitch: Vector 0.57 and newer substitute ${VAR} in the configuration only with VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true.
func (v Version) NeedsInterpolationSwitch() bool { return !v.Less(Version{0, 57, 0}) }

// Target is TargetVersion as a Version.
func Target() Version { v, _ := ParseVersion(TargetVersion); return v }

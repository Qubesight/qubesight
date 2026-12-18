// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ClickHouseBaseRef is the vendor ClickHouse server image of the current generation: the 26.8 LTS line (supported until 2027-08-27), newest patch on the registry at the
// time of the lock. It is the `deploy/images.lock` row (`node scripts/release/image-lock.mjs check`) and the BASE of the derived image below; it no longer ships on its own.
const ClickHouseBaseRef = "clickhouse/clickhouse-server:26.8.65.19"

// ClickHouseTargetRef is the ClickHouse server image of a 2.0.141 installation: the vendor image of ClickHouseBaseRef (by its locked digest) with the Ubuntu security update of
// the glibc packages the server really loads (deploy/derived/clickhouse/Containerfile, docs/security/CVE_VENDOR_IMAGES_2_0_141.md). Built by QubeSight, identity in the signed record of
// the release (internal/ownimages), not in deploy/images.lock. The name carries no ClickHouse mark on purpose (the vendor's trademark policy forbids marks in the name of a modified
// product); the tag starts with the vendor version, so every version rule below (ParseImageVersion) reads the same version from it.
const ClickHouseTargetRef = "qubesight/log-db:26.8.65.19-qs1"

// ClickHouseTargetLabel is what the screen shows as the ClickHouse target.
const ClickHouseTargetLabel = "26.8.65.19 qs1"

// IsDerivedClickHouse: the reference names the derived server image (any tag of that repository).
func IsDerivedClickHouse(ref string) bool {
	ref = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(ref), "docker.io/"), "library/")
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref == "qubesight/log-db"
}

// IsVendorClickHouse: the reference names the vendor's ClickHouse server image (any tag or digest, with or without the docker.io prefix).
func IsVendorClickHouse(ref string) bool {
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "docker.io/")
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref == "clickhouse/clickhouse-server"
}

// Version is a ClickHouse version "major.minor.patch.build" (24.3.18.7). Missing trailing numbers are zero ("24.3" = 24.3.0.0).
type Version struct{ Major, Minor, Patch, Build int }

// ParseVersion reads "24.3.18.7", "24.3", "v26.8.65.19-lts".
func ParseVersion(s string) (Version, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+ "); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 4 {
		return Version{}, false
	}
	var n [4]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 || v > 9999 {
			return Version{}, false
		}
		n[i] = v
	}
	return Version{n[0], n[1], n[2], n[3]}, true
}

func (v Version) String() string {
	return fmt.Sprintf("%d.%d.%d.%d", v.Major, v.Minor, v.Patch, v.Build)
}

// Line is "major.minor" (the release line, 24.3).
func (v Version) Line() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// Less orders versions.
func (v Version) Less(o Version) bool {
	a, b := [4]int{v.Major, v.Minor, v.Patch, v.Build}, [4]int{o.Major, o.Minor, o.Patch, o.Build}
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// ParseImageVersion reads the version from an image reference whose tag is a version ("clickhouse/clickhouse-server:24.3",
// "docker.io/clickhouse/clickhouse-server:26.8.65.19-alpine"). A reference without a tag, with a digest only or a non-version tag has none.
func ParseImageVersion(ref string) (Version, bool) {
	ref = strings.TrimSpace(ref)
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	slash := strings.LastIndex(ref, "/")
	colon := strings.LastIndex(ref, ":")
	if colon <= slash {
		return Version{}, false
	}
	return ParseVersion(ref[colon+1:])
}

// ClickHouseTargetVersion is the version of ClickHouseTargetRef.
func ClickHouseTargetVersion() Version {
	v, _ := ParseImageVersion(ClickHouseTargetRef)
	return v
}

// chRelease: the release date and whether the line is an LTS (https://github.com/ClickHouse/ClickHouse/blob/master/CHANGELOG.md and the changelog
// pages of https://clickhouse.com/docs/whats-new/changelog; dates are the release dates of the lines, read 2026-12-15).
type chRelease struct {
	date time.Time
	lts  bool
}

func d(y int, m time.Month, day int) time.Time { return time.Date(y, m, day, 0, 0, 0, 0, time.UTC) }

var chReleases = map[string]chRelease{
	"24.1": {d(2024, 1, 30), false}, "24.2": {d(2024, 2, 29), false}, "24.3": {d(2024, 3, 27), true}, "24.4": {d(2024, 4, 30), false},
	"24.5": {d(2024, 5, 30), false}, "24.6": {d(2024, 7, 1), false}, "24.7": {d(2024, 7, 30), false}, "24.8": {d(2024, 8, 20), true},
	"24.9": {d(2024, 9, 26), false}, "24.10": {d(2024, 10, 31), false}, "24.11": {d(2024, 11, 26), false}, "24.12": {d(2024, 12, 19), false},
	"25.1": {d(2025, 1, 28), false}, "25.2": {d(2025, 2, 27), false}, "25.3": {d(2025, 3, 20), true}, "25.4": {d(2025, 4, 22), false},
	"25.5": {d(2025, 5, 22), false}, "25.6": {d(2025, 6, 26), false}, "25.7": {d(2025, 7, 24), false}, "25.8": {d(2025, 8, 28), true},
	"25.9": {d(2025, 9, 25), false}, "25.10": {d(2025, 10, 31), false}, "25.11": {d(2025, 11, 27), false}, "25.12": {d(2025, 12, 18), false},
	"26.1": {d(2026, 1, 29), false}, "26.2": {d(2026, 2, 26), false}, "26.3": {d(2026, 3, 26), true}, "26.4": {d(2026, 4, 30), false},
	"26.5": {d(2026, 5, 21), false}, "26.6": {d(2026, 6, 25), false}, "26.7": {d(2026, 7, 22), false}, "26.8": {d(2026, 8, 27), true},
	"26.9": {d(2026, 9, 21), false}, "26.10": {d(2026, 10, 22), false}, "26.11": {d(2026, 11, 24), false},
}

// Vendor rule for several versions in one replicated cluster (https://clickhouse.com/docs/operations/update, "Multiple ClickHouse server versions in
// a cluster"): the vendor keeps a one-year compatibility window that includes two LTS versions; two versions work together when the difference is
// less than one year (or there are less than two LTS versions between them). Beyond that the vendor recommends an upgrade with downtime (stop all
// servers, upgrade all, run all) or an intermediate version.
const compatWindow = 365 * 24 * time.Hour

// MixedVersionsSupported: may a replica on `from` and one on `to` run side by side (the rolling upgrade of this mechanism). Unknown lines are not
// supported (conservative). Both conditions of the vendor text must hold here: the release gap is below one year AND fewer than two LTS versions
// lie between the two lines.
func MixedVersionsSupported(from, to Version) bool {
	a, okA := chReleases[from.Line()]
	b, okB := chReleases[to.Line()]
	if !okA || !okB {
		return false
	}
	if b.date.Before(a.date) {
		a, b = b, a
		from, to = to, from
	}
	if b.date.Sub(a.date) >= compatWindow {
		return false
	}
	return ltsBetween(a.date, b.date) < 2
}

func ltsBetween(a, b time.Time) int {
	n := 0
	for _, r := range chReleases {
		if r.lts && r.date.After(a) && r.date.Before(b) {
			n++
		}
	}
	return n
}

// DowngradeSupported: the vendor allows a downgrade only to a recent (less than one year old) version and only while none of the new features was
// used ("Downgrades" at the same URL). Even then this mechanism never automates it after the new version started: it is "may be impossible".
func DowngradeSupported(from, to Version) bool {
	return MixedVersionsSupported(from, to)
}

// ClickHouseMode is the strategy for moving a cluster from `from` to `to`.
func ClickHouseMode(from, to Version) Mode {
	if MixedVersionsSupported(from, to) {
		return ModeRolling
	}
	return ModeAllStop
}

// ReleaseGapMonths is the gap between the release dates of two lines in whole months (0 when a line is unknown), for the preview text.
func ReleaseGapMonths(from, to Version) int {
	a, okA := chReleases[from.Line()]
	b, okB := chReleases[to.Line()]
	if !okA || !okB {
		return 0
	}
	return int(b.date.Sub(a.date).Hours() / 24 / 30.44)
}

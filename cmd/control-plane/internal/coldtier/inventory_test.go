// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"strings"
	"testing"
	"time"
)

// The essence of the upgrade gate: the inventory diff. A lost version, changed content, a shortened/changed lock, a removed legal hold, a changed bucket lock and
// versioning count as differences; new versions are accepted only with allowNew.
func TestInventoryDiff(t *testing.T) {
	until := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func() Inventory {
		inv := Inventory{Bucket: "b", Lock: LockInfo{Exists: true, LockEnabled: true, Mode: "COMPLIANCE", Days: 30}, Versioning: "Enabled", Versions: map[string]VersionInfo{}}
		for _, v := range []VersionInfo{
			{Key: "daily/v1/d=1/day-1.parquet", VersionID: "v1", ETag: "e1", Size: 10, Latest: true, Mode: "COMPLIANCE", Until: until},
			{Key: "probes/x.json", VersionID: "v2", ETag: "e2", Size: 5, Latest: true, LegalHold: true},
			{Key: "activity/v1/a", VersionID: "m1", DeleteMarker: true, Latest: true},
		} {
			inv.Versions[versionKey(v.Key, v.VersionID)] = v
		}
		return inv
	}
	if d := mk().Diff(mk(), false, 0); len(d) != 0 {
		t.Fatalf("aynı envanter fark vermemeli: %v", d)
	}
	cases := map[string]func(*Inventory){
		"sürüm kayıp": func(i *Inventory) { delete(i.Versions, versionKey("daily/v1/d=1/day-1.parquet", "v1")) },
		"sürüm içeriği değişti": func(i *Inventory) {
			v := i.Versions[versionKey("daily/v1/d=1/day-1.parquet", "v1")]
			v.ETag = "x"
			i.Versions[versionKey(v.Key, v.VersionID)] = v
		},
		"kilit değişti": func(i *Inventory) {
			v := i.Versions[versionKey("daily/v1/d=1/day-1.parquet", "v1")]
			v.Until = until.Add(-time.Hour)
			i.Versions[versionKey(v.Key, v.VersionID)] = v
		},
		"yasal tutma değişti": func(i *Inventory) {
			v := i.Versions[versionKey("probes/x.json", "v2")]
			v.LegalHold = false
			i.Versions[versionKey(v.Key, v.VersionID)] = v
		},
		"bucket kilit ayarı": func(i *Inventory) { i.Lock.Mode = "GOVERNANCE" },
		"sürümleme değişti":  func(i *Inventory) { i.Versioning = "Suspended" },
		"yeni sürüm belirdi": func(i *Inventory) {
			i.Versions[versionKey("n", "v9")] = VersionInfo{Key: "n", VersionID: "v9", ETag: "e9", Latest: true}
		},
		"en son sürüm değişti": func(i *Inventory) {
			v := i.Versions[versionKey("probes/x.json", "v2")]
			v.Latest = false
			i.Versions[versionKey(v.Key, v.VersionID)] = v
		},
	}
	for want, mutate := range cases {
		after := mk()
		mutate(&after)
		d := mk().Diff(after, false, 0)
		if len(d) == 0 || !strings.Contains(strings.Join(d, "\n"), want) {
			t.Errorf("%s: fark bulunmalıydı, bulunan %v", want, d)
		}
	}
	// allowNew: new versions and a change of "latest" are accepted; the old versions themselves must still be identical.
	after := mk()
	after.Versions[versionKey("n", "v9")] = VersionInfo{Key: "n", VersionID: "v9", ETag: "e9", Latest: true}
	if d := mk().Diff(after, true, 0); len(d) != 0 {
		t.Fatalf("allowNew ile yeni sürüm fark sayılmamalı: %v", d)
	}
	if d := mk().Diff(Inventory{Bucket: "b", Versions: map[string]VersionInfo{}}, true, 1); len(d) != 1 {
		t.Fatalf("limit uygulanmalı: %v", d)
	}
}

func TestInventorySampleKeysCoversPrefixes(t *testing.T) {
	inv := Inventory{Versions: map[string]VersionInfo{}}
	for _, k := range []string{"activity/v1/a", "activity/v1/b", "daily/v1/c", "manifests/v1/d", "backups/e", "probes/f"} {
		inv.Versions[versionKey(k, "v")] = VersionInfo{Key: k, VersionID: "v", Latest: true}
	}
	inv.Versions[versionKey("gone", "m")] = VersionInfo{Key: "gone", VersionID: "m", Latest: true, DeleteMarker: true}
	got := inv.SampleKeys(8)
	seen := map[string]bool{}
	for _, k := range got {
		if k == "gone" {
			t.Fatal("silme işareti örneklenmemeli")
		}
		seen[strings.SplitN(k, "/", 2)[0]] = true
	}
	for _, p := range []string{"activity", "daily", "manifests", "backups", "probes"} {
		if !seen[p] {
			t.Fatalf("%s öneki örneklenmeli: %v", p, got)
		}
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package imageid

import (
	"errors"
	"strings"
	"testing"
)

func h64(c string) string { return "sha256:" + strings.Repeat(c, 64) }

var lockedMySQL = Locked{
	Repos:          []string{"mysql", "docker.io/library/mysql"},
	ConfigID:       h64("c"),
	IndexDigest:    h64("1"),
	ManifestDigest: h64("2"),
	Layers:         []string{h64("a"), h64("b")},
}

func TestLockedCheck(t *testing.T) {
	good := []string{h64("a"), h64("b")}
	cases := []struct {
		name string
		h    Held
		via  Via
		fail bool
		kind Kind
	}{
		{"classic store: the ID is the configuration digest", Held{ID: h64("c")}, ViaConfigID, false, 0},
		{"podman: ID without prefix, no layers needed", Held{ID: strings.Repeat("c", 64)}, ViaConfigID, false, 0},
		{"containerd store, index pulled by digest: ID is the index digest", Held{ID: h64("1"), RepoDigests: []string{"mysql@" + h64("1")}, Layers: good}, ViaManifest, false, 0},
		{"containerd store, single-platform load: ID is the manifest digest", Held{ID: h64("2"), Layers: good}, ViaManifest, false, 0},
		{"another ID, RepoDigests holds the locked index digest of the locked repository", Held{ID: h64("9"), RepoDigests: []string{"docker.io/library/mysql@" + h64("1")}, Layers: good}, ViaManifest, false, 0},
		{"another ID, RepoDigests holds the locked manifest digest", Held{ID: h64("9"), RepoDigests: []string{"mysql@" + h64("2")}, Layers: good}, ViaManifest, false, 0},
		{"layers of another image refuse", Held{ID: h64("1"), RepoDigests: []string{"mysql@" + h64("1")}, Layers: []string{h64("a"), h64("d")}}, "", true, KindNotLocked},
		{"one layer fewer refuses", Held{ID: h64("1"), Layers: []string{h64("a")}}, "", true, KindNotLocked},
		{"locked digest but no layer list reported refuses", Held{ID: h64("1"), RepoDigests: []string{"mysql@" + h64("1")}}, "", true, KindNotLocked},
		{"layers equal but no locked digest refuses", Held{ID: h64("9"), RepoDigests: []string{"mysql@" + h64("8")}, Layers: good}, "", true, KindNotLocked},
		{"locked digest of ANOTHER repository refuses", Held{ID: h64("9"), RepoDigests: []string{"evil/mysql@" + h64("1")}, Layers: good}, "", true, KindNotLocked},
		{"another ID and no RepoDigests refuses", Held{ID: h64("9"), Layers: good}, "", true, KindNotLocked},
		{"unreadable ID refuses", Held{Layers: good}, "", true, KindLoadedUnreadable},
		{"a digest-looking ID of another image with the right layers but no locked digest refuses", Held{ID: h64("7"), Layers: good}, "", true, KindNotLocked},
	}
	for _, c := range cases {
		via, err := lockedMySQL.Check(c.h)
		if c.fail {
			var e *Error
			if err == nil || !errors.As(err, &e) || e.Kind != c.kind {
				t.Errorf("%s: err %v, want kind %d", c.name, err, c.kind)
			}
			if lockedMySQL.Is(c.h) {
				t.Errorf("%s: Is accepted", c.name)
			}
			continue
		}
		if err != nil || via != c.via {
			t.Errorf("%s: via %q err %v", c.name, via, err)
		}
	}
	// a lock row without an image for the architecture accepts nothing
	if _, err := (Locked{}).Check(Held{ID: h64("1"), Layers: []string{h64("a")}}); err == nil {
		t.Fatal("an empty lock accepted an image")
	}
	// a lock with no layer list never accepts by manifest digest
	nl := lockedMySQL
	nl.Layers = nil
	if nl.Is(Held{ID: h64("1"), Layers: nil}) {
		t.Fatal("empty layer lists are equal but never an identity")
	}
}

func TestParseInspect(t *testing.T) {
	h, err := ParseInspect("sha256:" + strings.Repeat("1", 64) + `|["docker.io/library/mysql@` + h64("1") + `"]|["` + h64("a") + `","` + h64("b") + `"]` + "\n")
	if err != nil || len(h.RepoDigests) != 1 || len(h.Layers) != 2 || NormID(h.ID) != strings.Repeat("1", 64) {
		t.Fatalf("%+v %v", h, err)
	}
	h, err = ParseInspect("abc|null|null")
	if err != nil || len(h.RepoDigests) != 0 || len(h.Layers) != 0 {
		t.Fatalf("null lists: %+v %v", h, err)
	}
	for _, bad := range []string{"", "abc", "abc|[]", "|[]|[]", "abc|{|[]"} {
		if _, err := ParseInspect(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import "testing"

func TestSuggestCacheReturnsCopyAndBounds(t *testing.T) {
	c := &suggestCacheStore{entries: make(map[string]suggestCacheEntry)}
	c.set("k", []string{"a", "b"})
	got, ok := c.get("k")
	if !ok || len(got) != 2 {
		t.Fatalf("get = %v %v", got, ok)
	}
	got[0] = "mutated"
	again, _ := c.get("k")
	if again[0] != "a" {
		t.Fatalf("cache entry mutated through returned slice: %v", again)
	}
	for i := 0; i < suggestCacheMaxKeys+10; i++ {
		c.set(string(rune('A'+i%50))+string(rune(i)), []string{"x"})
	}
	if len(c.entries) > suggestCacheMaxKeys {
		t.Fatalf("cache grew past bound: %d", len(c.entries))
	}
}

func TestSuggestWindowKeyRoundsToMinute(t *testing.T) {
	if a, b := suggestWindowKey("2026-10-12 17:30:01"), suggestWindowKey("2026-10-12 17:30:59"); a != b {
		t.Fatalf("keys differ within one minute: %q %q", a, b)
	}
}

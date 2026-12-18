// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every link of the AI center must go to a page and tab id that really exist in ui/src/lib/nav.ts
// (2.0.119: the report builder tab was "create", the center linked "ai").
func TestAIHubLinksPointToExistingNavTabs(t *testing.T) {
	navB, err := os.ReadFile("../../../../ui/src/lib/nav.ts")
	if err != nil {
		t.Skipf("nav.ts okunamadı (arayüz kaynağı yok): %v", err)
	}
	nav := string(navB)
	// merkez -> sekme kimlikleri (HUB_TABS)
	start := strings.Index(nav, "export const HUB_TABS = {")
	end := strings.Index(nav, "export type HubId")
	if start < 0 || end < start {
		t.Fatal("HUB_TABS bulunamadı")
	}
	tabs := map[string]map[string]bool{}
	var cur string
	hubRe := regexp.MustCompile(`^  (\w+): \[`)
	idRe := regexp.MustCompile(`\{ id: '([\w-]+)'`)
	for _, ln := range strings.Split(nav[start:end], "\n") {
		if m := hubRe.FindStringSubmatch(ln); m != nil {
			cur = m[1]
			tabs[cur] = map[string]bool{}
			continue
		}
		if cur != "" {
			if m := idRe.FindStringSubmatch(ln); m != nil {
				tabs[cur][m[1]] = true
			}
		}
	}
	// sayfa yolu -> merkez
	pathHub := map[string]string{}
	hrefRe := regexp.MustCompile(`href: '([^']+)'.*hub: '(\w+)'`)
	for _, m := range hrefRe.FindAllStringSubmatch(nav, -1) {
		pathHub[m[1]] = m[2]
	}
	src, err := os.ReadFile("ai_hub.go")
	if err != nil {
		t.Fatal(err)
	}
	linkRe := regexp.MustCompile(`"(/[a-z/]*)(\?[^"]*)?"`)
	seen := 0
	for _, m := range linkRe.FindAllStringSubmatch(string(src), -1) {
		path, q := m[1], strings.TrimPrefix(m[2], "?")
		if !strings.Contains(m[0], "?tab=") && q == "" {
			continue
		}
		seen++
		hub, ok := pathHub[path]
		if !ok {
			t.Errorf("merkez bağlantısı %q: %s yolu nav.ts'te bir merkeze bağlı değil", m[0], path)
			continue
		}
		for _, kv := range strings.Split(q, "&") {
			if id, found := strings.CutPrefix(kv, "tab="); found && !tabs[hub][id] {
				t.Errorf("merkez bağlantısı %q: nav.ts'te %s merkezinde %q sekmesi yok", m[0], hub, id)
			}
		}
	}
	if seen < 4 {
		t.Fatalf("sekmeli bağlantı sayısı beklenenden az (%d): ayrıştırma bozuk olabilir", seen)
	}
}

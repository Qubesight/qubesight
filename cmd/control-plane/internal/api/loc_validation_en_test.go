// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var trLit = regexp.MustCompile(`(?:errors\.New|fmt\.Errorf)\("([^"%]*[ğüşıöçĞÜŞİÖÇ][^"%]*)"\)`)
var trChars = regexp.MustCompile(`[ğüşıöçĞÜŞİÖÇ]`)

// 2.0.131: Every Turkish errors.New message in the data sources flow has an English counterpart (no Turkish error shows in the English UI).
func TestScanFlowErrorsHaveEnglish(t *testing.T) {
	files, _ := filepath.Glob("assurance_scan*.go")
	more, _ := filepath.Glob(filepath.Join("..", "dbscan", "dbscan.go"))
	more = append(more, filepath.Join("..", "coldtier", "coldtier.go"))
	n := 0
	for _, f := range append(files, more...) {
		if filepath.Ext(f) != ".go" || len(f) > 8 && f[len(f)-8:] == "_test.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range trLit.FindAllStringSubmatch(string(b), -1) {
			n++
			en := textEN(m[1])
			if en == m[1] || trChars.MatchString(en) {
				t.Errorf("%s: no English for %q (got %q)", f, m[1], en)
			}
		}
	}
	min := 30
	if ee, _ := filepath.Glob("*_ee.go"); len(ee) == 0 {
		min = 10 // the scan flow itself is Enterprise code (*_ee.go), absent from an exported Community tree
	}
	if n < min {
		t.Fatalf("expected to scan the scan-flow errors, only %d literals", n)
	}
	for _, s := range []string{"bu ad taranamayan bir adrese çözülüyor (0.0.0.0): belirtilmemiş, çok noktalı yayın ya da bağlantı-yerel adresler taranamaz", "hedef keşfi: boom"} {
		if en := textEN(s); trChars.MatchString(en) || en == s {
			t.Errorf("pattern: %q -> %q", s, en)
		}
	}
	l := locOfErr(errNoPort())
	if l.EN != "the port must be between 1 and 65535" {
		t.Errorf("locOfErr: %+v", l)
	}
}

func errNoPort() error { return errors.New("bağlantı noktası 1-65535 arasında olmalı") }

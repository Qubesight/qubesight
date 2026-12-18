// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// 2.0.133 rehearsal round 1: every Turkish phrase written with errors.New / fmt.Errorf / benchErr in the packages whose errors can reach the user has an English
// counterpart (no Turkish letter remains in the textEN output). A missing translation means the response appears in Turkish in the English UI.
// If LIT_CHUNK=file.tsv (lines: file<TAB>phrase) is given only those phrases are checked (a convenience while writing translations).
func TestEveryTurkishErrorLiteralHasEnglish(t *testing.T) {
	re := regexp.MustCompile(`(?:errors\.New|fmt\.Errorf|benchErr)\((?:"[^"]*",\s*)?"((?:[^"\\]|\\.)*)"`)
	tr := regexp.MustCompile(`[çğıöşüÇĞİÖŞÜ]`)
	verb := pkgVerbRE
	only := map[string]bool{}
	if f := os.Getenv("LIT_CHUNK"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, ln := range strings.Split(string(b), "\n") {
			if p := strings.SplitN(ln, "\t", 2); len(p) == 2 {
				only[p[1]] = true
			}
		}
	}
	skip := []string{"/setup/", "/updater/", "/patch/", "locaudit", "/metadata/", "/jobs/"}
	n, bad := 0, 0
	_ = filepath.Walk("..", func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		for _, ex := range skip {
			if strings.Contains(p, ex) {
				return nil
			}
		}
		b, _ := os.ReadFile(p)
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "errL(") || strings.Contains(line, "errLf(") {
				continue
			}
			for _, m := range re.FindAllStringSubmatch(line, -1) {
				lit := m[1]
				if u, err := strconv.Unquote(`"` + lit + `"`); err == nil {
					lit = u // the real text at run time (escapes such as \" resolved)
				}
				if !tr.MatchString(lit) || (len(only) > 0 && !only[m[1]]) {
					continue
				}
				n++
				sample := verb.ReplaceAllString(strings.ReplaceAll(lit, "%d", "7"), "x")
				if e := textEN(sample); tr.MatchString(e) {
					bad++
					if bad <= 40 {
						t.Errorf("%s:%d: çevirisi yok: %q", strings.TrimPrefix(p, "../"), i+1, lit)
					}
				}
			}
		}
		return nil
	})
	if bad > 40 {
		t.Errorf("... toplam %d çevirisiz ifade (ilk 40 gösterildi)", bad)
	}
	if n < 5 {
		t.Fatalf("yalnız %d ifade bulundu; desen bozulmuş olabilir", n)
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 2.0.130 (AWS Marketplace review): the edition-related, user-visible texts are written in the "Enterprise özelliği / Enterprise feature" pattern;
// phrases like "lisans gerekir / needs a licence / unlock / until then" must not come back.
func TestEditionWordingNoLicenceNeeded(t *testing.T) {
	root := filepath.Join("..", "..") // cmd/control-plane
	banned := regexp.MustCompile(`(?i)(requires? an enterprise licen[cs]e|needs? an enterprise licen[cs]e|enterprise licen[cs]e (is )?(required|needed)|enterprise license required|enterprise lisansı gerek|enterprise lisansı ister|enterprise lisansı yüklü değil|resumes when a licen[cs]e is installed|once a licen[cs]e arrives|no guardium licen[cs]e|licen[cs]e needed|lisans gerekli — |requires? the enterprise edition|part of the enterprise edition|enterprise sürümündedir|enterprise sürümünde )`)
	var hits []string
	scanned := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "third_party" || d.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, "_test.go") || !(strings.HasSuffix(p, ".go") || strings.HasSuffix(p, ".yaml")) {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		scanned++
		for i, line := range strings.Split(string(b), "\n") {
			trim := strings.TrimSpace(line)
			if strings.HasPrefix(trim, "//") { // comment lines are not visible to the user
				continue
			}
			if m := banned.FindString(line); m != "" {
				hits = append(hits, p+":"+itoa(i+1)+": "+m)
			}
		}
		return nil
	})
	if scanned < 100 {
		t.Fatalf("taranan dosya sayısı beklenenden az: %d", scanned)
	}
	if len(hits) > 0 {
		t.Fatalf("sürümle ilgili yasak ifade (Enterprise özelliği / Enterprise feature kalıbını kullanın):\n%s", strings.Join(hits, "\n"))
	}
}

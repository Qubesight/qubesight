// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every errors.New / fmt.Errorf text in the package source must be in the TextEN table (so that no Turkish error remains in the EN UI).
func TestErrorTextENCoversPackageMessages(t *testing.T) {
	re := regexp.MustCompile(`(?:errors\.New|fmt\.Errorf)\("([^"]+)"`)
	files, _ := filepath.Glob("*.go")
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "errors_en.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			lit := m[1]
			if i := strings.Index(lit, "%"); i >= 0 {
				lit = lit[:i]
			}
			lit = strings.TrimRight(lit, " :(")
			if lit == "" {
				continue
			}
			n++
			if TextEN(lit) == lit {
				t.Errorf("%s: %q TextEN tablosunda yok", f, lit)
			}
		}
	}
	if n < 30 {
		t.Fatalf("kaynakta yalnız %d hata metni bulundu; desen bozulmuş olabilir", n)
	}
}

// The server's response (530 ...) stays as is, only the prefix is translated.
func TestErrorTextENKeepsServerReply(t *testing.T) {
	err := fmt.Errorf("MAIL FROM reddedildi: %w", errors.New("530 5.7.0 Authentication required"))
	if got, want := TextEN(err.Error()), "MAIL FROM rejected: 530 5.7.0 Authentication required"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := TextEN("RCPT TO reddedildi (a@example.com): 550 no such user"); got != "RCPT TO rejected (a@example.com): 550 no such user" {
		t.Fatalf("got %q", got)
	}
}

// Every phrase with Turkish letters in the error constructors in the source (errors.New, fmt.Errorf, Sprintf, msg:) must have been translated by TextEN with no Turkish letters left:
// texts whose prefix is translated but whose tail stays Turkish are caught (2.0.133 rehearsal: "istek başarısız", "hedef N döndürdü").
func TestErrorTextENLeavesNoTurkishLetters(t *testing.T) {
	lit := regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
	tr := regexp.MustCompile(`[çğıöşüÇĞİÖŞÜ]`)
	ctor := regexp.MustCompile(`errors\.New\(|fmt\.Errorf\(|fmt\.Sprintf\(|msg:`)
	files, _ := filepath.Glob("*.go")
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "errors_en.go" || f == "templates.go" || f == "templates_example.go" || f == "message.go" {
			continue
		}
		b, _ := os.ReadFile(f)
		for i, line := range strings.Split(string(b), "\n") {
			code := line
			if j := strings.Index(code, "//"); j >= 0 {
				code = code[:j]
			}
			if !ctor.MatchString(code) {
				continue
			}
			for _, m := range lit.FindAllStringSubmatch(code, -1) {
				if !tr.MatchString(m[1]) {
					continue
				}
				n++
				s := strings.ReplaceAll(m[1], "%d", "500")
				s = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`).ReplaceAllString(s, "x")
				if got := TextEN(s); tr.MatchString(got) {
					t.Errorf("%s:%d: %q çevirisi Türkçe harf bırakıyor: %q", f, i+1, m[1], got)
				}
			}
		}
	}
	if n < 20 {
		t.Fatalf("yalnız %d ifade bulundu; desen bozulmuş olabilir", n)
	}
}

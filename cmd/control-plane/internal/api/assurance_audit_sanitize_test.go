// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncIsUTF8AndNULSafe(t *testing.T) {
	// Cutting in the middle of a multi-byte character produces invalid UTF-8 and PostgreSQL rejects the whole row.
	in := strings.Repeat("ş", 10) // 2 bayt x 10
	for n := 0; n <= 22; n++ {
		out := trunc(in, n)
		if !utf8.ValidString(out) || len(out) > n {
			t.Fatalf("trunc(%d): %q geçerli UTF-8 değil ya da uzun", n, out)
		}
	}
	if got := trunc("a\x00b", 10); got != "ab" {
		t.Fatalf("NUL atılmalı: %q", got)
	}
	if got := trunc("ab\xffcd", 10); !utf8.ValidString(got) || !strings.Contains(got, "?") {
		t.Fatalf("geçersiz bayt değiştirilmeli: %q", got)
	}
	if got := trunc("kısa", 100); got != "kısa" {
		t.Fatalf("kısa metin değişmemeli: %q", got)
	}
}

func TestAuditDetailsAreSanitizedSoOneBadCharacterCannotDropABatch(t *testing.T) {
	out := auditDetails(map[string]any{"note": "a\x00b", "bad": "x\xffy", "list": []string{"p\x00q"}, "nested": map[string]any{"deep": "m\x00n"}, "n": 3})
	if out["note"] != "ab" || !utf8.ValidString(out["bad"].(string)) || out["list"].([]any)[0] != "pq" || out["nested"].(map[string]any)["deep"] != "mn" {
		t.Fatalf("Details değerleri temizlenmeli: %#v", out)
	}
}

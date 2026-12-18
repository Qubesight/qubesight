// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import (
	"regexp"
	"strings"
	"testing"
)

const validTCKN = "10000000146"

func TestReplaceTCKNDigitBoundary(t *testing.T) {
	for _, in := range []string{`\b` + validTCKN + `\b`, `"\\b` + validTCKN + `\\b"`, "a" + validTCKN, "_" + validTCKN + "_", "=" + validTCKN, validTCKN} {
		if got := ReplaceTCKN(in, "<TCKN>"); strings.Contains(got, validTCKN) {
			t.Errorf("not masked: %q -> %q", in, got)
		}
	}
	for _, in := range []string{"1" + validTCKN, validTCKN + "2", validTCKN + validTCKN, "12345678901"} {
		if got := ReplaceTCKN(in, "<TCKN>"); got != in {
			t.Errorf("must stay: %q -> %q", in, got)
		}
	}
}

func TestReplaceEmailsEncoded(t *testing.T) {
	for _, in := range []string{`\bali@x.com\b`, "ali%40x.com", `ali\u0040x.com`, `"ali@x.com"`, "=ali@x.com"} {
		if got := ReplaceEmails(in, "<EMAIL>"); strings.Contains(got, "x.com") {
			t.Errorf("not masked: %q -> %q", in, got)
		}
	}
}

func TestReplaceDelimitedCard(t *testing.T) {
	re := regexp.MustCompile(`\d(?:[ \-]?\d){12,18}`)
	if got := ReplaceDelimited(`\b4111111111111111\b`, re, "<CARD>", CardNumber); got != `\b<CARD>\b` {
		t.Errorf("card after \\b: %q", got)
	}
	if got := ReplaceDelimited("94111111111111111", re, "<CARD>", CardNumber); got != "94111111111111111" {
		t.Errorf("part of longer number: %q", got)
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/locaudit/staticscan"
)

var staticVerbRE = regexp.MustCompile(`%[-+# 0-9.]*[wsdvqxXtfgT]`)

// TestStaticLiteralsOfOtherPackagesHaveTwin (2.0.133): the Turkish error/response literals in other packages must get an English counterpart from the API's mapping
// tables (pairEN). These packages' messages reach the user through api; if absent from the table they appear in Turkish in the English UI.
func TestStaticLiteralsOfOtherPackagesHaveTwin(t *testing.T) {
	missing := 0
	for _, h := range staticscan.Scan("../..") {
		s := staticVerbRE.ReplaceAllString(h.Text, "X")
		if strings.Contains(h.Kind, "Turkish") {
			if _, en := pairEN(s); en != "" && !turkishRE.MatchString(en) {
				continue
			}
		} else if _, ok := trOfEnglish(s); ok {
			continue
		} else if _, ok := trOfEnglish(h.Text); ok {
			continue
		} else if _, ok := trOfEnglish(s + "X"); ok {
			continue
		}
		if staticscan.AllowedText(h.File, h.Text) {
			continue
		}
		missing++
		t.Errorf("%s:%d: no twin in the pairing tables for %q", h.File, h.Line, h.Text)
	}
	t.Logf("%d single-language literals without a twin", missing)
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"testing"
)

// The placeholder in the sample Filebeat configuration is shown in both languages: it must carry no language-specific letters or words (2.0.133 drill finding).
func TestFilebeatPlaceholdersAreLanguageNeutral(t *testing.T) {
	tr := regexp.MustCompile(`[çğıöşüÇĞİÖŞÜ]|sunucu|adres`)
	for _, v := range []string{filebeatKafkaPlaceholder, filebeatPasswordPlaceholder} {
		if tr.MatchString(v) {
			t.Fatalf("yer tutucu dile özgü: %q", v)
		}
	}
}

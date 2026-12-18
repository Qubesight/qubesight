// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package ingestallow

import "testing"

func TestSeedNoteFollowsTheInstallationLanguage(t *testing.T) {
	for lang, want := range map[string]string{"en": "install: server network", "tr": "kurulum: sunucunun ağı", "": "kurulum: sunucunun ağı"} {
		got := seedNote(func(k string) string {
			if k == "QUBESIGHT_DEFAULT_LANGUAGE" {
				return lang
			}
			return ""
		})
		if got != want {
			t.Errorf("dil %q: not %q, beklenen %q", lang, got, want)
		}
	}
}

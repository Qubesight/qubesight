// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
)

// The step details of the move card are built at READ time (2.0.140, lab4):
//
//   - The text of the "keep_old" step is produced from the move's state and timestamps (keep_until, retired_at, retired_by); the saved free text is not used. A move whose old store
//     was removed never says "stays until <date>" anywhere (including records written before it was removed).
//   - Every detail is bilingual: if there is no saved English (or it is a copy of the Turkish) it is translated from known Turkish patterns; for text that cannot be translated a neutral English
//     label is shown. No Turkish text appears in the English UI.

// textLooksTurkish: whether the text looks Turkish (Turkish letters or common Turkish words).
func textLooksTurkish(s string) bool {
	if strings.ContainsAny(s, "çğıöşüÇĞİÖŞÜ") {
		return true
	}
	l := " " + strings.ToLower(s) + " "
	for _, w := range []string{" dosya ", " dizin ", " satır ", " gün ", " günü ", " hata ", " depo ", " yüklenemedi", " başarısız", " ve ", " için ", " olmadı", " yok ", " kaldırıldı", " okunamadı"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

// moveTextEN chooses the English to show from the saved Turkish/English pair: the saved English if it is not Turkish; otherwise the table; otherwise neutral.
func moveTextEN(tr, en, neutral string) string {
	if strings.TrimSpace(tr) == "" && strings.TrimSpace(en) == "" {
		return ""
	}
	if en != "" && en != tr && !textLooksTurkish(en) {
		return en
	}
	for _, c := range []string{en, tr} {
		if c == "" {
			continue
		}
		if t := moveStepTextEN(c); t != "" && !textLooksTurkish(t) {
			return t
		}
		if t := clusterJobTextEN(c); t != "" && !textLooksTurkish(t) {
			return t
		}
		if t := coldTextEN(c); t != "" && !textLooksTurkish(t) {
			return t
		}
	}
	if !textLooksTurkish(tr) && !textLooksTurkish(en) {
		return firstNonEmpty(en, tr) // language-independent text (numbers, paths)
	}
	return neutral
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// The approval card's field names carry label_en for the English UI; one not in the dictionary (a raw key) goes as it is; reading back from the record is not broken.
func TestAIChangeFieldHasEnglishLabel(t *testing.T) {
	b, err := json.Marshal([]aiChangeField{{Label: "Önem", Before: "low", After: "high"}, {Label: "params.window_minutes", After: "5"}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `"label":"Önem","before":"low","after":"high","label_en":"Severity"`) || !strings.Contains(s, `"label_en":"params.window_minutes"`) {
		t.Fatal(s)
	}
	var back []aiChangeField
	if err := json.Unmarshal(b, &back); err != nil || back[0].Label != "Önem" || back[0].After != "high" {
		t.Fatalf("%v %+v", err, back)
	}
	for tr, en := range aiChangeFieldEN {
		if en == "" || strings.ContainsAny(en, "ığşİüöçÇĞŞÖÜ") {
			t.Fatalf("%s → %q", tr, en)
		}
	}
}

// Values are English too: rule type (AfterEN) and on/off; when read back from the record the English is kept (2.0.107 lab: "Tür: Yetki / hesap değişikliği", a Turkish product text).
func TestAIChangeFieldHasEnglishValue(t *testing.T) {
	b, _ := json.Marshal([]aiChangeField{{Label: "Tür", After: "Yetki / hesap değişikliği", AfterEN: "Privilege / account change"}, {Label: "Durum", Before: "kapalı", After: "açık"}})
	s := string(b)
	if !strings.Contains(s, `"after_en":"Privilege / account change"`) || !strings.Contains(s, `"after_en":"on"`) || !strings.Contains(s, `"before_en":"off"`) {
		t.Fatal(s)
	}
	var back []aiChangeField
	if err := json.Unmarshal(b, &back); err != nil || back[0].AfterEN != "Privilege / account change" {
		t.Fatalf("%v %+v", err, back)
	}
}

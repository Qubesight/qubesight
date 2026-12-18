// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// 2.0.130: the delivery queue row gives title_en / last_error_en, the group history gives group_name_en (no Turkish text remains in the English UI).
func TestOutboxItemFillEN(t *testing.T) {
	it := OutboxItem{Title: "Hassas tabloda işlem", TitleEN: "Operation on a sensitive table", LastError: "SMTP bağlantısı kurulamadı: dial tcp 10.0.0.1:25: i/o timeout"}
	it.fillEN()
	if it.TitleEN != "Operation on a sensitive table" {
		t.Fatalf("title_en korunmalı: %q", it.TitleEN)
	}
	if !strings.HasPrefix(it.LastErrorEN, "could not connect to the SMTP server") || !strings.Contains(it.LastErrorEN, "i/o timeout") {
		t.Fatalf("last_error_en: %q", it.LastErrorEN)
	}
	same := OutboxItem{Title: "x", TitleEN: "x", LastError: "550 mailbox unavailable"}
	same.fillEN()
	if same.TitleEN != "" || same.LastErrorEN != "" {
		t.Fatalf("Türkçeyle aynı metin için en alanı boş kalmalı: %+v", same)
	}
}

func TestBuiltinGroupNameEN(t *testing.T) {
	cases := map[string]string{
		"Düzenleme – SOX":                            "Regulation – SOX",
		"Duzenleme - SOX":                            "Regulation – SOX",
		"Sinif - Kisisel veri (PII)":                 "Class – Personal data (PII)",
		"Hassas – Kritik":                            "Sensitive – Critical",
		"Hassas - Tum hassas veriler (orta ve ustu)": "Sensitive – All sensitive data (medium and above)",
		"Regulation – GDPR":                          "Regulation – GDPR",
		"Benim grubum":                               "",
		"":                                           "",
	}
	for in, want := range cases {
		if got := builtinGroupNameEN(in); got != want {
			t.Errorf("builtinGroupNameEN(%q)=%q want %q", in, got, want)
		}
	}
	for _, b := range builtinGroups() { // all 14 ready-made groups (including the ASCII-folded form) are translated
		if builtinGroupNameEN(b.name) != b.nameEN || builtinGroupNameEN(foldASCIIName(b.name)) != b.nameEN {
			t.Errorf("hazır grup çevrilmiyor: %q", b.name)
		}
	}
}

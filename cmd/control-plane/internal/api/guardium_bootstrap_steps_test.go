// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The integration wizard (BootstrapHandler) has six steps; the old step 5 that loaded the report definitions to the Central Manager was removed
// (2.0.135). The step name is the identity in the UI: every step must have an English form, the numbers must be consecutive 1..6.
func TestBootstrapStepsAreSixAndLocalized(t *testing.T) {
	src, err := os.ReadFile("guardium.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`Step:\s+"(\d+)\. ([^"]+)"`)
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		seen[m[1]+". "+m[2]] = true
	}
	var names []string
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) != 6 {
		t.Fatalf("sihirbaz 6 adım üretmeli, bulunan %d: %v", len(names), names)
	}
	for i, n := range names {
		if !strings.HasPrefix(n, string(rune('1'+i))+". ") {
			t.Fatalf("adım numaraları ardışık değil: %v", names)
		}
		if bootstrapEN(n) == "" {
			t.Errorf("adımın İngilizcesi yok: %q", n)
		}
	}
	if got := bootstrapEN("5. Kalıcı Yapılandırma"); got != "5. Persistent configuration" {
		t.Errorf("5. adım EN = %q", got)
	}
	if got := bootstrapEN("6. Guardium SNMP → Kafka Akışı"); got != "6. Guardium SNMP → Kafka stream" {
		t.Errorf("6. adım EN = %q", got)
	}
}

// The wizard does not load a report definition to the Central Manager (the removed import_definitions call must not come back).
func TestBootstrapDoesNotImportReportDefinitions(t *testing.T) {
	src, err := os.ReadFile("guardium.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"import_definitions", "QubesightDefinitionsSQL", "Definitions Import", "Rapor Tanımları"} {
		if strings.Contains(string(src), banned) {
			t.Errorf("guardium.go %q içermemeli", banned)
		}
	}
	for tr := range bootstrapTextEN {
		if strings.Contains(tr, "Rapor Tanımları") || strings.Contains(tr, "rapor tanımları") {
			t.Errorf("kaldırılan adımın metni çeviri tablosunda kalmış: %q", tr)
		}
	}
}

// 2.0.135 rehearsal (Enterprise, Docker): step 6 failed with the Turkish "trap alıcısı IP'si otomatik belirlenemedi..." text on the English UI. Every error
// chooseQubeSightSNMPHost can return must have an English line without Turkish letters.
func TestBootstrapSNMPHostErrorsAreLocalized(t *testing.T) {
	cases := []string{
		snmpHostInContainerMsgTR,
		`QUBESIGHT_PUBLIC_HOST geçerli, erişilebilir bir IP olmalı: "0.0.0.0"`,
		`QUBESIGHT_PUBLIC_HOST geçerli, erişilebilir bir IP ya da ana makine adı olmalı: bad host`,
		`Guardium rotası üzerinden QubeSight IP'si belirlenemedi: no route`,
	}
	for _, tr := range cases {
		en := bootstrapEN(tr)
		if en == "" || en == tr || strings.ContainsAny(en, "çğıöşüÇĞİÖŞÜ") {
			t.Errorf("no English text for %q: %q", tr, en)
		}
	}
}

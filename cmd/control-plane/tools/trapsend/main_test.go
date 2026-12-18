// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/snmpd"
)

// Sample messages must be in the formats the receiver accepts: each one comes out of ParseTrap as an event and contains no line break.
func TestSamplesAreAcceptedByTheListener(t *testing.T) {
	now := time.Date(2026, 10, 19, 15, 30, 0, 0, time.UTC)
	for _, format := range []string{"leef", "json", "text", "forged", "extra", "full", "full-delayed", "all"} {
		list := samples(format, "qs_template_test", now)
		if len(list) == 0 {
			t.Fatalf("%s: örnek yok", format)
		}
		for i, s := range list {
			pkt := snmpd.EncodeV2CTrap("qubesight", map[string]string{oidBase + "1": s.text})
			_, lines, err := snmpd.ParseTrap(pkt)
			if err != nil || len(lines) != 1 {
				t.Fatalf("%s/%d %q: olay=%d hata=%v", format, i, s.name, len(lines), err)
			}
			if strings.ContainsAny(lines[0], "\r\n") {
				t.Errorf("%s: olay satırı satır sonu içermemeli: %q", s.name, lines[0])
			}
			if !strings.Contains(lines[0], "qs_template_test") {
				t.Errorf("%s: işaret yok: %q", s.name, lines[0])
			}
		}
	}
}

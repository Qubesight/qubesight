// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/sqlmask"
)

// The product's own pattern detections are added to the smart masking traces (2.0.99): the model sees the dashboard's decision such as "detector:sqli_exploitation".
func TestMaskSignalsIncludeProductDetectors(t *testing.T) {
	if len(secPatternDetectors()) < 4 {
		t.Fatalf("desen tespitleri derlenmeli: %d", len(secPatternDetectors()))
	}
	cases := []struct {
		sql, want string
	}{
		{"SELECT * FROM users WHERE ad = '' OR 1=1 -- x", "detector:sqli_exploitation"},
		{"SELECT name FROM users WHERE id = 1 UNION SELECT NULL, password FROM admins", "detector:sqli_data"},
		{"EXEC master..xp_cmdshell 'dir'", "detector:sqli_command"},
		{"SELECT * FROM t WHERE id = 1 AND pg_sleep(5) IS NULL", "detector:sqli_side_channel"},
	}
	for _, c := range cases {
		st := modelMaskStats{Signals: map[string]bool{}}
		masked, sig := maskStatement(c.sql, dataSmart, sqlmask.ColumnClass(nil), sqlmask.DialectUnknown, &st)
		if !containsStr(sig, c.want) {
			t.Errorf("%q: izler %v, beklenen %s", c.sql, sig, c.want)
		}
		for _, s := range sig {
			if strings.Contains(s, "password") || strings.Contains(s, "dir") && strings.HasPrefix(s, "detector:") && s != "detector:sqli_command" {
				t.Errorf("iz değer içermemeli: %s", s)
			}
		}
		if strings.Contains(masked, "'dir'") {
			t.Errorf("değer maskelenmeli: %s", masked)
		}
		if _, ok := st.Signals[c.want]; !ok {
			t.Errorf("özet izlerinde yok: %s", c.want)
		}
	}
	st := modelMaskStats{Signals: map[string]bool{}}
	if _, sig := maskStatement("SELECT ad, soyad FROM musteri WHERE id = 42", dataSmart, nil, sqlmask.DialectUnknown, &st); len(productDetectorSignals("SELECT ad, soyad FROM musteri WHERE id = 42")) != 0 {
		t.Errorf("sıradan sorgu tespit izi almamalı: %v", sig)
	}
	// A trace is given in strict mode too (the SQL text does not go).
	if _, sig := maskStatement("SELECT * FROM users WHERE ad = '' OR 1=1 -- x", dataStrict, nil, sqlmask.DialectUnknown, &st); !containsStr(sig, "detector:sqli_exploitation") {
		t.Errorf("sıkı kip izi: %v", sig)
	}
}

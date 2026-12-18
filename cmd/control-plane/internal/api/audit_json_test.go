// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"testing"
)

// The before/after fields of audit records are written to jsonb; the values are user/monitored system data. JSON built by hand would become invalid for a value carrying a quote/backslash/newline
// (PostgreSQL would give an insert error, the record would drop) or would inject an extra key.
func TestJSONTextStaysValidAndKeepsValuesLiteral(t *testing.T) {
	hostile := []string{`h"ost`, `a\b`, "l1\nl2", `x","admin":true,"y":"`, "\x00\x1f", `{"k":"v"}`, "çok-dilli ✓"}
	for _, v := range hostile {
		var got map[string]interface{}
		if err := json.Unmarshal([]byte(jsonText(map[string]interface{}{"target_host": v})), &got); err != nil {
			t.Fatalf("%q: geçersiz JSON: %v", v, err)
		}
		if got["target_host"] != v || len(got) != 1 {
			t.Errorf("%q: değer birebir korunmalı ve fazladan anahtar olmamalı: %v", v, got)
		}
	}
	if jsonText(make(chan int)) != "{}" {
		t.Error("serileştirilemeyen değer {} olmalı")
	}
}

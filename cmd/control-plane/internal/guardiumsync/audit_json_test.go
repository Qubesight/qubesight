// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import (
	"encoding/json"
	"testing"
)

func TestValidJSONOrRawNeverProducesInvalidJSONForJsonb(t *testing.T) {
	if got := validJSONOrRaw(`{"a":1}`); got != `{"a":1}` {
		t.Errorf("geçerli JSON olduğu gibi kalmalı: %s", got)
	}
	for _, bad := range []string{`{"target_host":"a"b"}`, `{broken`, "plain text", "", `{"a":1} trailing`} {
		got := validJSONOrRaw(bad)
		var m map[string]string
		if err := json.Unmarshal([]byte(got), &m); err != nil {
			t.Fatalf("%q: sonuç geçerli JSON olmalı: %v", bad, err)
		}
		if bad != "" && m["raw"] != bad {
			t.Errorf("%q: ham metin korunmalı: %v", bad, m)
		}
	}
}
